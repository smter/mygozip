#!/usr/bin/env node
// Cross-toolchain verification for the Windows native shell extension.
//
// Verifies the isolated ARM64 (aarch64-w64-mingw32) build path without
// touching user state: no HKCU writes, no MSIX packaging or signing, no
// certificates, no Gatekeeper or UserData changes, and no Wine execution of
// ARM64 binaries. All outputs stay under the repository tmp/ directory.
//
// Usage:
//   node native/shell/windows/scripts/test-cross-toolchain.mjs \
//     --toolchain-bin <unpacked-llvm-mingw>/bin \
//     [--work tmp/windows-arm64-cross-build/test-cross] \
//     [--archive-sha256 <sha256-of-toolchain-archive>]
//
// The toolchain must be an unpacked official llvm-mingw macOS universal
// release staged under tmp/ (see issues/145-windows-arm64-cross-build.md).
// The script builds the ARM64 production DLL + smoke EXE and the ARM64 test
// DLL + test harness from the committed sources/generated table, then audits
// them with an independent PE parser and llvm-objdump. It NEVER runs the
// ARM64 binaries; the harness is produced but not executed.
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, "../../../..");
const buildScript = path.join(here, "build-windows-shell.sh");
const NL = String.fromCharCode(10);

function usageFail(message) {
  console.error("FAIL: " + message);
  console.error("usage: node test-cross-toolchain.mjs [--toolchain-bin DIR] [--work DIR] [--archive-sha256 HEX]");
  process.exit(2);
}

let toolchainArg = "";
let workArg = "";
let archiveShaArg = "";
const argv = process.argv.slice(2);
for (let i = 0; i < argv.length; i += 1) {
  const a = argv[i];
  if (a === "--toolchain-bin") {
    if (i + 1 >= argv.length) usageFail("missing value for --toolchain-bin");
    toolchainArg = argv[++i];
  } else if (a.startsWith("--toolchain-bin=")) {
    toolchainArg = a.slice("--toolchain-bin=".length);
    if (toolchainArg.length === 0) usageFail("missing value for --toolchain-bin");
  } else if (a === "--work") {
    if (i + 1 >= argv.length) usageFail("missing value for --work");
    workArg = argv[++i];
  } else if (a.startsWith("--work=")) {
    workArg = a.slice("--work=".length);
    if (workArg.length === 0) usageFail("missing value for --work");
  } else if (a === "--archive-sha256") {
    if (i + 1 >= argv.length) usageFail("missing value for --archive-sha256");
    archiveShaArg = argv[++i];
  } else if (a.startsWith("--archive-sha256=")) {
    archiveShaArg = a.slice("--archive-sha256=".length);
    if (archiveShaArg.length === 0) usageFail("missing value for --archive-sha256");
  } else if (a === "--help" || a === "-h") {
    console.log("usage: node test-cross-toolchain.mjs [--toolchain-bin DIR] [--work DIR] [--archive-sha256 HEX]");
    process.exit(0);
  } else {
    usageFail("unknown argument: " + a);
  }
}

let archiveSha = (archiveShaArg || process.env.MYGOZIP_LLVM_MINGW_ARCHIVE_SHA256 || "").toLowerCase();
if (archiveSha.length > 0 && !/^[0-9a-f]{64}$/.test(archiveSha)) {
  usageFail("--archive-sha256 must be 64 hex characters");
}

const defaultWork = path.join(root, "tmp/windows-arm64-cross-build/test-cross");
const workRoot = path.resolve(workArg || defaultWork);
const tmpRoot = path.resolve(root, "tmp");
if (!workRoot.startsWith(tmpRoot + path.sep)) {
  usageFail("--work must stay inside the repository tmp/ directory: " + workRoot);
}

let selectedToolchain = toolchainArg || process.env.MYGOZIP_SHELL_TOOLCHAIN_BIN || "";
if (selectedToolchain.length === 0) {
  const base = path.join(root, "tmp/windows-arm64-cross-build/toolchain/extract-root");
  if (fs.existsSync(base)) {
    for (const name of fs.readdirSync(base).sort()) {
      const cand = path.join(base, name, "bin");
      if (fs.existsSync(path.join(cand, "aarch64-w64-mingw32-clang++")) || fs.existsSync(path.join(cand, "aarch64-w64-mingw32-g++"))) {
        selectedToolchain = cand;
        break;
      }
    }
  }
}
if (selectedToolchain.length === 0) {
  console.error("FAIL: no staged aarch64-w64-mingw32 toolchain found.");
  console.error("Stage an official llvm-mingw release under tmp/ (see issues/145-windows-arm64-cross-build.md) and pass --toolchain-bin DIR or MYGOZIP_SHELL_TOOLCHAIN_BIN=DIR.");
  process.exit(2);
}
const toolchainBin = path.resolve(selectedToolchain);
if (!fs.existsSync(toolchainBin) || !fs.statSync(toolchainBin).isDirectory()) {
  console.error("FAIL: toolchain bin directory not found: " + toolchainBin);
  process.exit(2);
}
const tcRoot = path.dirname(toolchainBin);
const realTcRoot = fs.realpathSync(tcRoot);
let compiler = "";
for (const name of ["aarch64-w64-mingw32-clang++", "aarch64-w64-mingw32-g++"]) {
  const cand = path.join(toolchainBin, name);
  try {
    fs.accessSync(cand, fs.constants.X_OK);
    compiler = cand;
    break;
  } catch {
    // try the next candidate
  }
}
const windres = path.join(toolchainBin, "aarch64-w64-mingw32-windres");
const objdump = path.join(toolchainBin, "llvm-objdump");
if (compiler.length === 0) {
  console.error("FAIL: no aarch64 compiler in " + toolchainBin);
  process.exit(2);
}
if (!fs.existsSync(windres)) {
  console.error("FAIL: aarch64-w64-mingw32-windres missing in " + toolchainBin);
  process.exit(2);
}
if (!fs.existsSync(objdump)) {
  console.error("FAIL: llvm-objdump missing in " + toolchainBin + " (same-toolchain binary audit required)");
  process.exit(2);
}

function findInPath(command) {
  const pathVar = process.env.PATH || "";
  for (const dir of pathVar.split(path.delimiter)) {
    if (dir.length === 0) continue;
    const candidate = path.join(dir, command);
    try {
      fs.accessSync(candidate, fs.constants.X_OK);
      return candidate;
    } catch {
      // keep looking
    }
  }
  return null;
}
const gitBin = findInPath("git");
if (!gitBin) usageFail("git not found in PATH");

const logsDir = path.join(workRoot, "logs");
fs.rmSync(workRoot, { recursive: true, force: true });
fs.mkdirSync(logsDir, { recursive: true });

let checkCount = 0;
const failures = [];
const invokedFiles = [];
const transcripts = [];

function check(ok, name, detail) {
  checkCount += 1;
  if (ok) {
    console.log("PASS " + name);
  } else {
    failures.push(name);
    console.log("FAIL " + name + (detail ? " :: " + detail : ""));
  }
  return !!ok;
}

function baseEnv(extra) {
  const env = { ...process.env };
  for (const key of ["CXX", "WINDRES", "MYGOZIP_SHELL_TOOLCHAIN_BIN", "MYGOZIP_SHELL_WORK", "NODE", "CC", "CXXFLAGS", "LDFLAGS", "MYGOZIP_LLVM_MINGW_ARCHIVE_SHA256"]) {
    delete env[key];
  }
  return Object.assign(env, extra || {});
}

function run(name, file, args, opts) {
  opts = opts || {};
  const env = opts.env || baseEnv();
  const cwd = opts.cwd || root;
  const started = Date.now();
  const res = spawnSync(file, args, {
    cwd,
    env,
    input: opts.input,
    encoding: "utf8",
    timeout: opts.timeout || 600000,
    maxBuffer: 256 * 1024 * 1024,
  });
  const elapsed = Date.now() - started;
  const status = res.status;
  const stdout = res.stdout || "";
  const stderr = res.stderr || (res.error ? String(res.error.stack || res.error) : "");
  const cmd = [file].concat(args).map((x) => JSON.stringify(x)).join(" ");
  const transcript = "$ " + cmd + NL + "exit=" + status + " signal=" + (res.signal || "none") + " elapsed_ms=" + elapsed + NL + "--- stdout ---" + NL + stdout + NL + "--- stderr ---" + NL + stderr + NL;
  fs.writeFileSync(path.join(logsDir, name + ".log"), transcript);
  transcripts.push({ name, transcript });
  invokedFiles.push(file);
  return { status, signal: res.signal, stdout, stderr, elapsed, error: res.error };
}

function sha256File(file) {
  const h = crypto.createHash("sha256");
  h.update(fs.readFileSync(file));
  return h.digest("hex");
}

function freshWork(name) {
  const dir = path.join(workRoot, name);
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });
  return dir;
}

function listFiles(dir) {
  if (!fs.existsSync(dir)) return [];
  const out = [];
  const walk = (d) => {
    for (const ent of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, ent.name);
      if (ent.isDirectory()) walk(p);
      else out.push(p);
    }
  };
  walk(dir);
  return out.sort();
}

function artifactFiles(dir) {
  return listFiles(dir).filter((p) => {
    const low = p.toLowerCase();
    return low.endsWith(".dll") || low.endsWith(".exe");
  });
}

function sortedUnique(arr) {
  return Array.from(new Set(arr)).sort();
}

function sameArray(a, b) {
  return a.length === b.length && a.every((v, i) => v === b[i]);
}

function isInside(child, parent) {
  const r = fs.realpathSync(child);
  return r === parent || r.startsWith(parent + path.sep);
}

function readText(file) {
  return fs.existsSync(file) ? fs.readFileSync(file, "utf8") : "";
}

// Independent minimal PE32+ parser (no external tools).
function parsePE(file) {
  const b = fs.readFileSync(file);
  const len = b.length;
  function u16(off) {
    if (off < 0 || off + 2 > len) throw new Error("PE read out of bounds at " + off);
    return b.readUInt16LE(off);
  }
  function u32(off) {
    if (off < 0 || off + 4 > len) throw new Error("PE read out of bounds at " + off);
    return b.readUInt32LE(off);
  }
  function cstr(off) {
    if (off < 0 || off >= len) throw new Error("PE string out of bounds");
    let end = off;
    while (end < len && b[end] !== 0) {
      if (end - off > 512) throw new Error("PE string too long");
      end += 1;
    }
    if (end >= len) throw new Error("unterminated PE string");
    return b.toString("latin1", off, end);
  }
  if (len < 0x40 || b.readUInt16LE(0) !== 0x5a4d) throw new Error("missing MZ");
  const pe = u32(0x3c);
  if (u32(pe) !== 0x00004550) throw new Error("missing PE signature");
  const machine = u16(pe + 4);
  const numSections = u16(pe + 6);
  const sizeOfOptionalHeader = u16(pe + 20);
  const characteristics = u16(pe + 22);
  const opt = pe + 24;
  const magic = u16(opt);
  if (magic !== 0x20b) throw new Error("not PE32+ (optional magic 0x" + magic.toString(16) + ")");
  const sizeOfHeaders = u32(opt + 60);
  const numDirs = u32(opt + 108);
  const dirs = opt + 112;
  const sections = [];
  const sectStart = opt + sizeOfOptionalHeader;
  for (let i = 0; i < numSections; i += 1) {
    const s = sectStart + i * 40;
    sections.push({
      name: b.toString("latin1", s, s + 8).split(String.fromCharCode(0))[0],
      va: u32(s + 12),
      vsize: u32(s + 8),
      rawSize: u32(s + 16),
      rawPtr: u32(s + 20),
    });
  }
  function rvaToOff(rva) {
    if (rva < sizeOfHeaders) return rva;
    for (const s of sections) {
      if (rva >= s.va && rva < s.va + Math.max(s.vsize, s.rawSize)) {
        if (rva - s.va >= s.rawSize) throw new Error("RVA in uninitialized section data");
        return s.rawPtr + (rva - s.va);
      }
    }
    throw new Error("RVA not mapped: 0x" + rva.toString(16));
  }
  function dirRva(index) {
    if (index >= numDirs) return 0;
    return u32(dirs + index * 8);
  }
  const exportsList = [];
  const importDlls = [];
  const expRva = dirRva(0);
  if (expRva !== 0) {
    const expOff = rvaToOff(expRva);
    const nameCount = u32(expOff + 24);
    const funcCount = u32(expOff + 20);
    const namesRva = u32(expOff + 32);
    if (nameCount > 4096 || funcCount > 4096) throw new Error("unreasonable export table");
    if (nameCount > 0) {
      const namesOff = rvaToOff(namesRva);
      for (let i = 0; i < nameCount; i += 1) {
        const nameRva = u32(namesOff + i * 4);
        exportsList.push(cstr(rvaToOff(nameRva)));
      }
    }
  }
  const impRva = dirRva(1);
  if (impRva !== 0) {
    let off = rvaToOff(impRva);
    for (let i = 0; i < 512; i += 1) {
      const nameRva = u32(off + 12);
      if (nameRva === 0) break;
      importDlls.push(cstr(rvaToOff(nameRva)));
      off += 20;
    }
  }
  return {
    machine,
    magic,
    characteristics,
    isDll: (characteristics & 0x2000) !== 0,
    exports: exportsList,
    imports: importDlls,
    sections,
    size: len,
  };
}

const SYSTEM_DLLS = new Set([
  "kernel32.dll", "advapi32.dll", "ole32.dll", "oleaut32.dll", "shell32.dll",
  "user32.dll", "shlwapi.dll", "rpcrt4.dll", "ucrtbase.dll", "ntdll.dll",
]);
const DENIED_DLLS = new Set([
  "ws2_32.dll", "wsock32.dll", "wininet.dll", "winhttp.dll", "urlmon.dll",
  "crypt32.dll", "credui.dll", "secur32.dll", "netapi32.dll", "bcrypt.dll",
  "ncrypt.dll", "mswsock.dll", "dnsapi.dll", "winmm.dll", "userenv.dll",
  "samcli.dll", "wldap32.dll",
]);
function isSystemImport(dll) {
  const low = dll.toLowerCase();
  if (DENIED_DLLS.has(low)) return false;
  if (SYSTEM_DLLS.has(low)) return true;
  return low.startsWith("api-ms-win-crt-") && low.endsWith(".dll");
}

const BASE_EXPORTS = ["DllCanUnloadNow", "DllGetClassObject"];
const TEST_HOOKS = [
  "MyGoZipShell_TestClearError",
  "MyGoZipShell_TestClearLaunch",
  "MyGoZipShell_TestClearPolicyOverride",
  "MyGoZipShell_TestLastErrorText",
  "MyGoZipShell_TestLastLaunchCommandLine",
  "MyGoZipShell_TestLastLaunchExe",
  "MyGoZipShell_TestSetErrorCapture",
  "MyGoZipShell_TestSetLaunchCapture",
  "MyGoZipShell_TestSetPolicyText",
];
const EXPECTED_PROD_EXPORTS = sortedUnique(BASE_EXPORTS);
const EXPECTED_TEST_EXPORTS = sortedUnique(BASE_EXPORTS.concat(TEST_HOOKS));

function parseObjdumpExports(text) {
  const lines = text.split(NL).map((l) => (l.endsWith(String.fromCharCode(13)) ? l.slice(0, -1) : l));
  let start = -1;
  for (let i = 0; i < lines.length; i += 1) {
    if (lines[i].trim() === "Export Table:") { start = i; break; }
  }
  if (start < 0) return [];
  const names = [];
  for (let i = start + 1; i < lines.length; i += 1) {
    const line = lines[i].trim();
    if (line.length === 0) {
      if (names.length > 0) break;
      continue;
    }
    const parts = line.split(" ").filter((x) => x.length > 0);
    if (parts.length === 3 && Number.isInteger(Number(parts[0])) && parts[1].startsWith("0x")) {
      names.push(parts[2]);
    } else if (names.length > 0) {
      break;
    }
  }
  return names;
}

function parseObjdumpImports(text) {
  const names = [];
  for (const rawLine of text.split(NL)) {
    const line = rawLine.trim();
    if (line.startsWith("DLL Name:")) names.push(line.slice("DLL Name:".length).trim());
  }
  return names;
}

function stripCppNonCode(source) {
  let out = "";
  let i = 0;
  let state = "code";
  while (i < source.length) {
    const c = source[i];
    const n = i + 1 < source.length ? source[i + 1] : "";
    if (state === "code") {
      if (c === "/" && n === "/") { out += "  "; i += 2; state = "line"; continue; }
      if (c === "/" && n === "*") { out += "  "; i += 2; state = "block"; continue; }
      if (c === String.fromCharCode(34)) { out += " "; i += 1; state = "str"; continue; }
      if (c === String.fromCharCode(39)) { out += " "; i += 1; state = "char"; continue; }
      out += c; i += 1; continue;
    }
    if (state === "line") {
      if (c === NL) { out += NL; state = "code"; } else { out += " "; }
      i += 1; continue;
    }
    if (state === "block") {
      if (c === "*" && n === "/") { out += "  "; i += 2; state = "code"; } else { out += c === NL ? NL : " "; i += 1; }
      continue;
    }
    if (state === "str") {
      if (c === String.fromCharCode(92) && i + 1 < source.length) { out += "  "; i += 2; continue; }
      if (c === String.fromCharCode(34)) { out += " "; i += 1; state = "code"; continue; }
      out += c === NL ? NL : " "; i += 1; continue;
    }
    if (state === "char") {
      if (c === String.fromCharCode(92) && i + 1 < source.length) { out += "  "; i += 2; continue; }
      if (c === String.fromCharCode(39)) { out += " "; i += 1; state = "code"; continue; }
      out += c === NL ? NL : " "; i += 1; continue;
    }
    out += c; i += 1;
  }
  return out;
}

function failTranscripts() {
  const badTokens = ["hkcu", "signtool", "makeappx", "makemsix", "add-appxpackage", "certutil", "new-selfsignedcertificate", "spctl", "gatekeeper"];
  const bad = [];
  for (const t of transcripts) {
    const tokens = new Set((t.transcript.match(/[A-Za-z_][A-Za-z0-9_-]*/g) || []).map((x) => x.toLowerCase()));
    const hit = badTokens.filter((x) => tokens.has(x));
    if (hit.length > 0) bad.push(t.name + "(" + hit.join(",") + ")");
  }
  return bad;
}

console.log("== provenance ==");
console.log("work=" + workRoot);
console.log("toolchain=" + toolchainBin);
console.log("compiler=" + compiler);
console.log("archive_sha256=" + (archiveSha || "(not supplied)"));

const provenanceDir = path.join(workRoot, "provenance");
fs.mkdirSync(provenanceDir, { recursive: true });

// --- Fixed committed source inputs -------------------------------------
const fixedPaths = [
  "native/shell/windows/src",
  "native/shell/windows/tests",
  "native/shell/windows/identity.json",
  "native/shell/windows/MyGoZipShell.def",
  "native/shell/windows/resources.rc",
  "native/shell/generated",
  "native/shell/windows/scripts/gen-guids.mjs",
  "native/shell/windows/scripts/check-identity.mjs",
  "native/shell/windows/scripts/gen-fixture.mjs",
];
let gitWorktree = false;
let headSha = "ARCHIVE";
let headInfo = "no git metadata (fixed archive)";
let genLog = "";
let trackedFixed = [];
const topRes = run("git-toplevel", gitBin, ["rev-parse", "--show-toplevel"], { cwd: root });
if (topRes.status === 0 && topRes.stdout.trim().length > 0) {
  const top = path.resolve(topRes.stdout.trim());
  // An extracted archive may sit inside a parent repository (for example
  // under tmp/), so only treat this root as a git worktree when the
  // discovered toplevel is exactly this root.
  gitWorktree = fs.realpathSync(top) === fs.realpathSync(root) && fs.existsSync(path.join(root, ".git"));
}
if (gitWorktree) {
  const headRes = run("git-head", gitBin, ["rev-parse", "HEAD"], { cwd: root });
  headSha = headRes.stdout.trim();
  check(/^[0-9a-f]{40}$/.test(headSha), "repository HEAD resolved to a full commit SHA", headSha);
  const headInfoRes = run("git-head-info", gitBin, ["show", "-s", "--format=%cI %s", "HEAD"], { cwd: root });
  headInfo = headInfoRes.stdout.trim();
  const statusRes = run("git-status-fixed-inputs", gitBin, ["status", "--porcelain", "--untracked-files=all", "--"].concat(fixedPaths), { cwd: root });
  check(statusRes.status === 0 && statusRes.stdout.trim().length === 0, "fixed cpp/generated/identity inputs are committed and unmodified", statusRes.stdout.trim().slice(0, 400));
  const lsRes = run("git-ls-files-fixed-inputs", gitBin, ["ls-files", "-z", "--"].concat(fixedPaths), { cwd: root });
  trackedFixed = lsRes.stdout.split(String.fromCharCode(0)).filter((x) => x.length > 0).sort();
  check(trackedFixed.includes("native/shell/generated/shell_menu_win.h"), "committed generated shell_menu_win.h is present");
  check(trackedFixed.includes("native/shell/windows/src/bridge.cpp"), "committed C++ shell sources are present");
  const trackedCpp = trackedFixed.filter((p) => p.startsWith("native/shell/windows/src/") && (p.endsWith(".cpp") || p.endsWith(".h"))).sort();
  const onDiskCpp = fs.readdirSync(path.join(here, "..", "src")).filter((n) => n.endsWith(".cpp") || n.endsWith(".h")).map((n) => "native/shell/windows/src/" + n).sort();
  check(sameArray(trackedCpp, onDiskCpp), "all C++ sources in src/ are tracked (no untracked source)");
  const genLogRes = run("git-log-generated", gitBin, ["log", "-1", "--format=%H %cI %s", "--", "native/shell/generated/shell_menu_win.h"], { cwd: root });
  genLog = genLogRes.stdout.trim();
  check(/^[0-9a-f]{40} /.test(genLog), "generated header commit recorded", genLog);
} else {
  // A fixed archive exported by git archive has no .git metadata; its
  // inputs are fixed by construction and hashed below. Running inside a git
  // worktree enables the stronger clean-status and tracked-source checks.
  check(fs.existsSync(path.join(root, "native/shell/generated/shell_menu_win.h")), "fixed archive contains generated shell_menu_win.h");
  check(fs.existsSync(path.join(root, "native/shell/windows/src/bridge.cpp")), "fixed archive contains C++ shell sources");
  check(!fs.existsSync(path.join(root, ".git")), "archive mode: no git metadata in the fixed snapshot");
  for (const rel of fixedPaths) {
    const full = path.join(root, rel);
    if (!fs.existsSync(full)) continue;
    if (fs.statSync(full).isDirectory()) {
      for (const f of listFiles(full)) trackedFixed.push(path.relative(root, f).split(path.sep).join("/"));
    } else {
      trackedFixed.push(rel);
    }
  }
  trackedFixed.sort();
}
const sourceHashes = {};
const sourceHashLines = [];
for (const rel of trackedFixed) {
  const digest = sha256File(path.join(root, rel));
  sourceHashes[rel] = digest;
  sourceHashLines.push(digest + "  " + rel);
}
fs.writeFileSync(path.join(provenanceDir, "source-hashes.txt"), sourceHashLines.join(NL) + NL);

// --- Toolchain provenance and same-source headers/CRT/STL -------------
const tcRealCompiler = fs.realpathSync(compiler);
check(tcRealCompiler.startsWith(realTcRoot + path.sep), "compiler resolves inside the isolated toolchain root", tcRealCompiler);
check(fs.realpathSync(windres).startsWith(realTcRoot + path.sep), "windres resolves inside the isolated toolchain root");
check(fs.realpathSync(objdump).startsWith(realTcRoot + path.sep), "llvm-objdump resolves inside the isolated toolchain root");
const dumpRes = run("toolchain-dumpmachine", compiler, ["-dumpmachine"]);
const dumpTarget = dumpRes.stdout.trim();
check(dumpRes.status === 0 && dumpTarget.startsWith("aarch64-"), "aarch64 compiler reports an aarch64 target", dumpTarget);
const versionRes = run("toolchain-version", compiler, ["--version"]);
const compilerVersion = versionRes.stdout.split(NL)[0] || "";
check(versionRes.status === 0 && compilerVersion.length > 0, "aarch64 compiler version is available", compilerVersion);
const resDirRes = run("toolchain-resource-dir", compiler, ["-print-resource-dir"]);
const resourceDir = resDirRes.stdout.trim().split(NL)[0] || "";
let resDirInside = false;
try { resDirInside = resDirRes.status === 0 && resourceDir.length > 0 && isInside(resourceDir, realTcRoot); } catch { resDirInside = false; }
check(resDirInside, "compiler resource dir resolves inside the isolated toolchain root", resourceDir);
const probeRes = run("toolchain-include-probe", compiler, ["-std=c++17", "-v", "-E", "-x", "c++", "-", "-o", "/dev/null"], { input: "#include <iostream>" + NL + "#include <windows.h>" + NL + "#include <new>" + NL });
const includePaths = [];
let collectingIncludes = false;
for (const rawLine of (probeRes.stderr || "").split(NL)) {
  const line = rawLine.trim();
  if (line.includes("#include <...> search starts here:")) { collectingIncludes = true; continue; }
  if (line.includes("End of search list.")) { collectingIncludes = false; continue; }
  if (collectingIncludes && line.length > 0) includePaths.push(line);
}
check(probeRes.status === 0, "compiler include probe exit 0", probeRes.stderr.slice(-500));
let allIncludesInside = includePaths.length > 0;
for (const p of includePaths) {
  try { if (!isInside(p, realTcRoot)) allIncludesInside = false; } catch { allIncludesInside = false; }
}
check(allIncludesInside, "all compiler include search paths resolve inside the isolated toolchain root", includePaths.join(" ; "));
const incNorm = includePaths.map((p) => p.split(path.sep).join("/"));
check(incNorm.some((p) => p.endsWith("/aarch64-w64-mingw32/include/c++/v1")), "libc++ STL headers come from the isolated toolchain");
check(incNorm.some((p) => p.endsWith("/aarch64-w64-mingw32/include")), "Windows/UCRT headers come from the isolated toolchain");
check(incNorm.some((p) => p.includes("/lib/clang/") && p.endsWith("/include")), "compiler builtin headers come from the isolated toolchain");
const sysrootFiles = [
  "aarch64-w64-mingw32/include/windows.h",
  "aarch64-w64-mingw32/include/c++/v1/iostream",
  "aarch64-w64-mingw32/include/c++/v1/new",
  "aarch64-w64-mingw32/lib/crt2.o",
  "aarch64-w64-mingw32/lib/libc++.a",
  "aarch64-w64-mingw32/lib/libc++abi.a",
  "aarch64-w64-mingw32/lib/libunwind.a",
];
for (const rel of sysrootFiles) {
  check(fs.existsSync(path.join(tcRoot, rel)), "isolated toolchain contains " + rel);
}
const toolHashes = {};
const hashTargets = [
  ["compiler", tcRealCompiler],
  ["windres", windres],
  ["llvm-objdump", objdump],
  ["clang-driver", path.join(toolchainBin, "clang")],
  ["windows.h", path.join(tcRoot, "aarch64-w64-mingw32/include/windows.h")],
  ["libc++-iostream", path.join(tcRoot, "aarch64-w64-mingw32/include/c++/v1/iostream")],
  ["libc++-new", path.join(tcRoot, "aarch64-w64-mingw32/include/c++/v1/new")],
  ["crt2.o", path.join(tcRoot, "aarch64-w64-mingw32/lib/crt2.o")],
  ["libc++.a", path.join(tcRoot, "aarch64-w64-mingw32/lib/libc++.a")],
  ["libc++abi.a", path.join(tcRoot, "aarch64-w64-mingw32/lib/libc++abi.a")],
  ["libunwind.a", path.join(tcRoot, "aarch64-w64-mingw32/lib/libunwind.a")],
];
for (const pair of hashTargets) {
  if (fs.existsSync(pair[1])) toolHashes[pair[0]] = sha256File(pair[1]);
}

// --- ARM64 production build via explicit --toolchain-bin ---------------
const prodWork = freshWork("work-arm64-prod");
const prodEnv = baseEnv({
  MYGOZIP_SHELL_WORK: prodWork,
  MYGOZIP_SHELL_TOOLCHAIN_BIN: path.join(workRoot, "env-toolchain-must-be-ignored"),
});
const prodRes = run("build-arm64-prod-flag", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", toolchainBin], { env: prodEnv });
check(prodRes.status === 0, "ARM64 production build exit 0 via --toolchain-bin (flag overrides invalid env)", "exit=" + prodRes.status + " stderr=" + prodRes.stderr.slice(0, 500));
const prodDll = path.join(prodWork, "build/arm64/production/MyGoZipShell.dll");
const prodSmoke = path.join(prodWork, "build/arm64/production/MyGoZipShellProdSmoke.exe");
check(fs.existsSync(prodDll), "ARM64 production DLL produced", prodDll);
check(fs.existsSync(prodSmoke), "ARM64 production smoke EXE produced", prodSmoke);
const prodArtifacts = artifactFiles(prodWork);
check(sameArray(prodArtifacts.map((p) => path.relative(prodWork, p)).sort(), ["build/arm64/production/MyGoZipShell.dll", "build/arm64/production/MyGoZipShellProdSmoke.exe"]), "production build produced only the expected ARM64 DLL and smoke EXE", prodArtifacts.join(","));
check(!fs.existsSync(path.join(prodWork, "build/arm64/test")), "production build did not create test outputs");
check(fs.existsSync(path.join(prodWork, "logs/build-info-arm64-production.txt")), "production build wrote build-info evidence");
const prodInfo = readText(path.join(prodWork, "logs/build-info-arm64-production.txt"));
check(prodInfo.includes("mode=production arch=arm64"), "build-info records mode=production arch=arm64");
check(prodInfo.includes("compiler=" + compiler), "build-info records the isolated aarch64 compiler", compiler);
check(prodInfo.includes("compiler_target=" + dumpTarget), "build-info records the aarch64 compiler target", dumpTarget);
check(prodInfo.includes("windres=" + windres), "build-info records the isolated windres");
check(prodInfo.includes("toolchain_bin=" + toolchainBin), "build-info records the explicit toolchain bin");
check(prodInfo.includes("Aarch64"), "build-info file(1) output reports Aarch64");
const prodLog = readText(path.join(prodWork, "logs/build-arm64-production.log"));
check(!prodLog.includes("fixture_shell_menu_win"), "production compile used the committed generated table, not a fixture");

// --- ARM64 test build via env + spaced/shell-metachar path -------------
const spacedRoot = path.join(workRoot, "space assets");
fs.mkdirSync(spacedRoot, { recursive: true });
const spacedToolName = "tool chain $(touch arm64-injection-marker) ;x";
const spacedToolBin = path.join(spacedRoot, spacedToolName);
fs.symlinkSync(fs.realpathSync(toolchainBin), spacedToolBin, "dir");
const spacedWork = path.join(workRoot, "work path with spaces");
fs.rmSync(spacedWork, { recursive: true, force: true });
const testEnv = baseEnv({ MYGOZIP_SHELL_TOOLCHAIN_BIN: spacedToolBin, MYGOZIP_SHELL_WORK: spacedWork });
const testRes = run("build-arm64-test-env-spaced", "/bin/bash", [buildScript, "--arch", "arm64", "--test"], { env: testEnv });
check(testRes.status === 0, "ARM64 test build exit 0 via env toolchain source with spaces/metacharacters", "exit=" + testRes.status + " stderr=" + testRes.stderr.slice(0, 500));
const testDll = path.join(spacedWork, "build/arm64/test/MyGoZipShellTest.dll");
const testExe = path.join(spacedWork, "build/arm64/test/MyGoZipShellTests.exe");
check(fs.existsSync(testDll), "ARM64 test DLL produced", testDll);
check(fs.existsSync(testExe), "ARM64 test harness EXE produced (not executed)", testExe);
const testArtifacts = artifactFiles(spacedWork);
check(sameArray(testArtifacts.map((p) => path.relative(spacedWork, p)).sort(), ["build/arm64/test/MyGoZipShellTest.dll", "build/arm64/test/MyGoZipShellTests.exe"]), "test build produced only the expected ARM64 test DLL and harness", testArtifacts.join(","));
check(!fs.existsSync(path.join(root, "arm64-injection-marker")), "shell metacharacters in toolchain path did not execute (no marker in repo root)");
check(!fs.existsSync(path.join(workRoot, "arm64-injection-marker")), "shell metacharacters in toolchain path did not execute (no marker in work root)");
const testInfo = readText(path.join(spacedWork, "logs/build-info-arm64-test.txt"));
check(testInfo.includes("mode=test arch=arm64"), "test build-info records mode=test arch=arm64");
check(testInfo.includes("toolchain_bin=" + spacedToolBin), "test build-info records the env toolchain bin path literally");
check(testInfo.includes("compiler=" + path.join(spacedToolBin, "aarch64-w64-mingw32-clang++")) || testInfo.includes("compiler=" + path.join(spacedToolBin, "aarch64-w64-mingw32-g++")), "test build-info records the env aarch64 compiler");
check(testInfo.includes("compiler_target=" + dumpTarget), "test build-info records the aarch64 compiler target");
check(testInfo.includes("MyGoZipShellTests.exe"), "test build-info lists the ARM64 harness");

// --- Explicit --toolchain-bin flag value with spaces/metacharacters ----
const flagSpacedWork = path.join(workRoot, "work flag path with spaces");
fs.rmSync(flagSpacedWork, { recursive: true, force: true });
const flagSpacedRes = run("build-arm64-flag-spaced-path", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", spacedToolBin, "--test"], { env: baseEnv({ MYGOZIP_SHELL_WORK: flagSpacedWork }) });
check(flagSpacedRes.status === 0, "--toolchain-bin flag value with spaces/metacharacters builds ARM64", "exit=" + flagSpacedRes.status + " stderr=" + flagSpacedRes.stderr.slice(0, 400));
const flagSpacedDll = path.join(flagSpacedWork, "build/arm64/test/MyGoZipShellTest.dll");
const flagSpacedExe = path.join(flagSpacedWork, "build/arm64/test/MyGoZipShellTests.exe");
check(fs.existsSync(flagSpacedDll) && fs.existsSync(flagSpacedExe), "--toolchain-bin spaced flag build produced the ARM64 test DLL and harness");
let flagSpacedMachine = 0;
try { flagSpacedMachine = parsePE(flagSpacedDll).machine; } catch { flagSpacedMachine = 0; }
check(flagSpacedMachine === 0xaa64, "--toolchain-bin spaced flag artifacts are PE machine 0xAA64", "got 0x" + flagSpacedMachine.toString(16));
check(!fs.existsSync(path.join(root, "arm64-injection-marker")) && !fs.existsSync(path.join(workRoot, "arm64-injection-marker")), "spaced --toolchain-bin flag path does not execute shell metacharacters");

// --- Independent PE parser + real objdump audits -----------------------
function auditArmArtifact(label, file, kind) {
  if (!check(fs.existsSync(file), label + ": artifact exists", file)) return null;
  check(path.resolve(file).startsWith(path.resolve(workRoot) + path.sep), label + ": artifact stays under the tmp work directory");
  let pe;
  try { pe = parsePE(file); } catch (err) { check(false, label + ": independent PE parse", String(err && err.message || err)); return null; }
  check(pe.machine === 0xaa64, label + ": PE machine is 0xAA64 (ARM64)", "got 0x" + pe.machine.toString(16));
  check(pe.magic === 0x20b, label + ": PE32+ optional header", "got 0x" + pe.magic.toString(16));
  const wantDll = kind === "prod-dll" || kind === "test-dll";
  check(pe.isDll === wantDll, label + ": " + (wantDll ? "DLL characteristic set" : "EXE characteristic (not DLL)"));
  const imports = pe.imports.map((d) => d.toLowerCase());
  const badImports = imports.filter((d) => !isSystemImport(d));
  check(imports.length > 0, label + ": has an import table");
  check(badImports.length === 0, label + ": imports only allowlisted system DLLs", badImports.join(","));
  check(imports.some((d) => d.startsWith("api-ms-win-crt-")), label + ": uses UCRT API-set imports");
  check(!imports.some((d) => DENIED_DLLS.has(d)), label + ": no network/crypto/credential DLL imports");
  const exps = sortedUnique(pe.exports);
  if (kind === "prod-dll") {
    check(sameArray(exps, EXPECTED_PROD_EXPORTS), label + ": exports are exactly DllGetClassObject + DllCanUnloadNow", exps.join(","));
    check(!exps.some((n) => n.includes("Test") || n.includes("Register")), label + ": no test hooks or COM registration exports");
  } else if (kind === "test-dll") {
    check(sameArray(exps, EXPECTED_TEST_EXPORTS), label + ": exports are exactly 2 COM + 9 test hooks", exps.join(","));
    check(BASE_EXPORTS.every((n) => exps.includes(n)), label + ": COM exports present");
    check(TEST_HOOKS.every((n) => exps.includes(n)), label + ": all 9 test hooks present");
    check(!exps.some((n) => n.includes("Register")), label + ": no COM registration exports");
  } else if (kind === "test-exe") {
    check(sameArray(exps, sortedUnique(TEST_HOOKS)), label + ": harness EXE exports exactly the 9 test hooks", exps.join(","));
  } else {
    check(exps.length === 0, label + ": production smoke EXE has no export table entries", exps.join(","));
  }
  return pe;
}

function auditWithObjdump(label, file, pe) {
  const fRes = run(label + "-objdump-f", objdump, ["-f", file]);
  check(fRes.status === 0, label + ": llvm-objdump -f exit 0", fRes.stderr.slice(0, 300));
  check(fRes.stdout.includes("file format coff-arm64"), label + ": objdump reports file format coff-arm64");
  check(fRes.stdout.split(NL).some((l) => l.trim().startsWith("architecture:") && l.includes("aarch64")), label + ": objdump reports architecture aarch64");
  const pRes = run(label + "-objdump-p", objdump, ["-p", file]);
  check(pRes.status === 0, label + ": llvm-objdump -p exit 0", pRes.stderr.slice(0, 300));
  const odExports = sortedUnique(parseObjdumpExports(pRes.stdout));
  const odImports = sortedUnique(parseObjdumpImports(pRes.stdout).map((d) => d.toLowerCase()));
  const peExports = sortedUnique(pe.exports);
  const peImports = sortedUnique(pe.imports.map((d) => d.toLowerCase()));
  check(sameArray(odExports, peExports), label + ": objdump exports match independent PE parser", "objdump=" + odExports.join(",") + " parser=" + peExports.join(","));
  check(sameArray(odImports, peImports), label + ": objdump imports match independent PE parser", "objdump=" + odImports.join(",") + " parser=" + peImports.join(","));
  check(!pRes.stdout.includes("DllRegisterServer") && !pRes.stdout.includes("DllUnregisterServer"), label + ": objdump export table has no registration exports");
  if (label.startsWith("prod")) {
    check(!pRes.stdout.includes("MyGoZipShell_Test"), label + ": production export surface has no test hooks");
  }
}

const peProdDll = auditArmArtifact("prod DLL", prodDll, "prod-dll");
const peProdSmoke = auditArmArtifact("prod smoke EXE", prodSmoke, "prod-exe");
const peTestDll = auditArmArtifact("test DLL", testDll, "test-dll");
const peTestExe = auditArmArtifact("test harness EXE", testExe, "test-exe");
for (const pair of [["prod DLL", prodDll, peProdDll], ["prod smoke EXE", prodSmoke, peProdSmoke], ["test DLL", testDll, peTestDll], ["test harness EXE", testExe, peTestExe]]) {
  if (pair[2]) auditWithObjdump(pair[0], pair[1], pair[2]);
}

// --- Negative: missing tools, wrong arch, lying wrapper, injection ----
const missRoot = path.join(workRoot, "missing-toolchain");
const missWork = path.join(missRoot, "work");
const missRes = run("build-arm64-missing-compiler", "/bin/bash", [buildScript, "--arch", "arm64"], { env: baseEnv({ PATH: "/usr/bin:/bin", MYGOZIP_SHELL_WORK: missWork }) });
check(missRes.status === 3, "missing ARM64 compiler exits 3", "exit=" + missRes.status);
check(missRes.stderr.includes("no ARM64 DLL is produced"), "missing ARM64 compiler message says no ARM64 DLL is produced");
check(artifactFiles(missRoot).length === 0, "missing ARM64 compiler leaves no DLL/EXE artifact");
check(!fs.existsSync(missWork), "missing ARM64 compiler creates no work outputs");

const noTcWork = path.join(workRoot, "nonexistent-toolchain/work");
const noTcRes = run("build-arm64-nonexistent-toolchain-bin", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", path.join(workRoot, "no-such-toolchain-bin")], { env: baseEnv({ MYGOZIP_SHELL_WORK: noTcWork }) });
check(noTcRes.status === 3, "nonexistent --toolchain-bin exits 3", "exit=" + noTcRes.status);
check(noTcRes.stderr.includes("toolchain bin directory not found"), "nonexistent --toolchain-bin reports the missing directory");
check(noTcRes.stderr.includes("no ARM64 DLL is produced"), "nonexistent --toolchain-bin says no ARM64 DLL is produced");
check(artifactFiles(path.dirname(noTcWork)).length === 0 && !fs.existsSync(noTcWork), "nonexistent --toolchain-bin creates no outputs");

const noWrRoot = path.join(workRoot, "fake-missing-windres");
const noWrBin = path.join(noWrRoot, "bin");
fs.mkdirSync(noWrBin, { recursive: true });
fs.symlinkSync(fs.realpathSync(compiler), path.join(noWrBin, "aarch64-w64-mingw32-clang++"));
const noWrRes = run("build-arm64-missing-windres", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", noWrBin], { env: baseEnv({ MYGOZIP_SHELL_WORK: path.join(noWrRoot, "work") }) });
check(noWrRes.status === 3, "missing ARM64 windres exits 3", "exit=" + noWrRes.status);
check(noWrRes.stderr.includes("windres not found"), "missing ARM64 windres is reported");
check(noWrRes.stderr.includes("no ARM64 DLL is produced"), "missing ARM64 windres says no ARM64 DLL is produced");
check(artifactFiles(noWrRoot).length === 0 && !fs.existsSync(path.join(noWrRoot, "work")), "missing ARM64 windres creates no outputs");

const x64gxx = findInPath("x86_64-w64-mingw32-g++");
const x64windres = findInPath("x86_64-w64-mingw32-windres");
check(!!x64gxx && !!x64windres, "host x64 MinGW compiler/windres available for wrong-arch negative tests", String(x64gxx) + " " + String(x64windres));
if (x64gxx && x64windres) {
  const wrongRoot = path.join(workRoot, "fake-wrong-target");
  const wrongBin = path.join(wrongRoot, "bin");
  fs.mkdirSync(wrongBin, { recursive: true });
  fs.symlinkSync(x64gxx, path.join(wrongBin, "aarch64-w64-mingw32-clang++"));
  fs.symlinkSync(x64windres, path.join(wrongBin, "aarch64-w64-mingw32-windres"));
  const wrongWork = path.join(wrongRoot, "work");
  const wrongRes = run("build-arm64-wrong-target-compiler", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", wrongBin], { env: baseEnv({ MYGOZIP_SHELL_WORK: wrongWork }) });
  check(wrongRes.status === 5, "x64 compiler behind an aarch64 name is rejected with exit 5", "exit=" + wrongRes.status);
  check(wrongRes.stderr.includes("expected aarch64"), "wrong-target error names the expected aarch64 target");
  check(wrongRes.stderr.includes("mislabeled"), "wrong-target error refuses mislabeled artifacts");
  check(artifactFiles(wrongRoot).length === 0 && !fs.existsSync(wrongWork), "wrong-target compiler creates no artifacts or work outputs");

  const lieRoot = path.join(workRoot, "fake-lying-wrapper");
  const lieBin = path.join(lieRoot, "bin");
  fs.mkdirSync(lieBin, { recursive: true });
  const lieCompiler = path.join(lieBin, "aarch64-w64-mingw32-clang++");
  const lieLines = [
    "#!/bin/sh",
    "if [ \"$1\" = \"-dumpmachine\" ]; then echo aarch64-w64-mingw32; exit 0; fi",
    "exec \"" + x64gxx + "\" \"$@\"",
    "",
  ];
  fs.writeFileSync(lieCompiler, lieLines.join(NL), { mode: 0o755 });
  const lieWindres = path.join(lieBin, "aarch64-w64-mingw32-windres");
  fs.writeFileSync(lieWindres, ["#!/bin/sh", "exec \"" + x64windres + "\" \"$@\"", ""].join(NL), { mode: 0o755 });
  const lieWork = path.join(lieRoot, "work");
  const lieRes = run("build-arm64-lying-wrapper", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", lieBin], { env: baseEnv({ MYGOZIP_SHELL_WORK: lieWork }) });
  check(lieRes.status === 5, "lying aarch64 wrapper emitting an x64 PE is rejected with exit 5", "exit=" + lieRes.status);
  check(lieRes.stderr.includes("PE machine") && lieRes.stderr.includes("expected 0xaa64"), "PE machine mismatch is reported with expected 0xaa64", lieRes.stderr.slice(0, 400));
  check(lieRes.stderr.includes("removing build outputs"), "lying wrapper output cleanup is reported");
  check(artifactFiles(lieRoot).length === 0, "lying wrapper leaves no mislabeled DLL/EXE artifact");
}

const invMarker = path.join(root, "arm64-injection-marker");
const archInjectRes = run("build-injection-arch-argument", "/bin/bash", [buildScript, "--arch", "arm64;touch arm64-injection-marker"], { env: baseEnv({ MYGOZIP_SHELL_WORK: path.join(workRoot, "injection-arch/work") }) });
check(archInjectRes.status === 2, "unsupported arch argument exits 2", "exit=" + archInjectRes.status);
check(!fs.existsSync(invMarker), "unsupported arch argument does not execute shell metacharacters");
const badArchRes = run("build-unsupported-arch", "/bin/bash", [buildScript, "--arch", "armv7"], { env: baseEnv({ MYGOZIP_SHELL_WORK: path.join(workRoot, "unsupported-arch/work") }) });
check(badArchRes.status === 2 && badArchRes.stderr.includes("unsupported arch: armv7"), "plain unsupported arch is rejected with exit 2");
const unknownRes = run("build-unknown-argument", "/bin/bash", [buildScript, "--evil"], { env: baseEnv() });
check(unknownRes.status === 2, "unknown build argument exits 2");
const missingValRes = run("build-missing-toolchain-value", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin"], { env: baseEnv() });
check(missingValRes.status === 2, "missing --toolchain-bin value exits 2");
const tcInjectRes = run("build-injection-toolchain-path", "/bin/bash", [buildScript, "--arch", "arm64", "--toolchain-bin", "none;touch arm64-injection-marker"], { env: baseEnv({ MYGOZIP_SHELL_WORK: path.join(workRoot, "injection-toolchain/work") }) });
check(tcInjectRes.status === 3, "nonexistent toolchain path with metacharacters exits 3", "exit=" + tcInjectRes.status);
check(!fs.existsSync(invMarker), "toolchain path metacharacters do not execute shell commands");

// --- Static source audit (committed code only) -------------------------
const srcDir = path.join(here, "..", "src");
const strippedSources = new Map();
for (const name of fs.readdirSync(srcDir).filter((n) => n.endsWith(".cpp") || n.endsWith(".h")).sort()) {
  strippedSources.set(name, stripCppNonCode(fs.readFileSync(path.join(srcDir, name), "utf8")));
}
const allIdentifiers = [];
for (const [name, text] of strippedSources) {
  const re = /[A-Za-z_][A-Za-z0-9_]*/g;
  let m;
  while ((m = re.exec(text)) !== null) {
    const line = text.slice(0, m.index).split(NL).length;
    allIdentifiers.push({ file: name, line, token: m[0] });
  }
}
function tokensWhere(predicate) { return allIdentifiers.filter((x) => predicate(x.token)); }
const regTokens = tokensWhere((t) => t.startsWith("Reg"));
const regTokenSet = sortedUnique(regTokens.map((x) => x.token));
check(sameArray(regTokenSet, ["RegCloseKey", "RegOpenKeyExW", "RegQueryValueExW"]), "registry API tokens are limited to read-only RegOpenKeyExW/RegQueryValueExW/RegCloseKey", regTokenSet.join(","));
check(regTokens.every((x) => x.file === "policy.cpp"), "registry API calls appear only in policy.cpp", sortedUnique(regTokens.map((x) => x.file)).join(","));
const forbiddenProcess = new Set(["ShellExecute", "ShellExecuteEx", "WinExec", "CreateProcessA", "CreateProcessAsUserA", "CreateProcessAsUserW", "system", "popen", "_popen", "execv", "execve", "execl", "execlp", "execvp", "Start-Process"]);
const badProcess = tokensWhere((t) => forbiddenProcess.has(t));
check(badProcess.length === 0, "no ShellExecute/WinExec/system/popen/alternate process creation APIs", badProcess.map((x) => x.file + ":" + x.line + ":" + x.token).join(","));
const cpw = tokensWhere((t) => t === "CreateProcessW");
check(cpw.length === 1 && cpw[0].file === "bridge.cpp", "CreateProcessW occurs exactly once, in bridge.cpp", cpw.map((x) => x.file + ":" + x.line).join(","));
const forbiddenNet = new Set(["socket", "connect", "send", "recv", "getaddrinfo", "WSAStartup", "WSASocketW", "WSASocketA", "WSASend", "WSARecv", "SHGetKnownFolderPath", "AcquireCredentialsHandleW", "AcquireCredentialsHandleA"]);
const netPrefixes = ["WinHttp", "InternetOpen", "InternetConnect", "URLDownload", "Crypt", "Cert", "SignerSign", "Cred", "WSA"];
const badNet = tokensWhere((t) => forbiddenNet.has(t) || netPrefixes.some((p) => t.startsWith(p)));
check(badNet.length === 0, "no network/crypto/certificate/credential API tokens in shell sources", badNet.map((x) => x.file + ":" + x.line + ":" + x.token).join(","));
const fileApi = new Set(["CreateFileA", "CreateFileW", "WriteFile", "ReadFile", "DeleteFileA", "DeleteFileW", "MoveFileA", "MoveFileW", "MoveFileExA", "MoveFileExW", "CopyFileA", "CopyFileW", "CopyFileExA", "CopyFileExW", "CreateDirectoryA", "CreateDirectoryW", "SHFileOperationW", "SHFileOperationA", "IFileOperation", "ReplaceFileW", "SetFileAttributesW"]);
const badFile = tokensWhere((t) => fileApi.has(t) || t.startsWith("WriteFile") || t.startsWith("ReadFile"));
check(badFile.length === 0, "no file write/delete/copy API tokens in shell sources", badFile.map((x) => x.file + ":" + x.line + ":" + x.token).join(","));
const regExports = tokensWhere((t) => t === "DllRegisterServer" || t === "DllUnregisterServer");
check(regExports.length === 0, "DllRegisterServer/DllUnregisterServer are not implemented in code");
const hookDefs = tokensWhere((t) => t.startsWith("MyGoZipShell_Test"));
check(hookDefs.length === TEST_HOOKS.length && hookDefs.every((x) => x.file === "test_hooks.cpp"), "all 9 test hook names are defined only in test_hooks.cpp", hookDefs.map((x) => x.file + ":" + x.token).join(","));
const testingMacro = tokensWhere((t) => t === "MYGOZIP_SHELL_TESTING");
const testingFiles = sortedUnique(testingMacro.map((x) => x.file));
check(sameArray(testingFiles, ["bridge.cpp", "policy.cpp", "table_access.h", "test_hooks.cpp", "test_hooks.h"]), "MYGOZIP_SHELL_TESTING is confined to the test hook/guard files", testingFiles.join(","));
const thText = (strippedSources.get("test_hooks.cpp") || "").trim();
const thGuard = thText.indexOf("#if defined(MYGOZIP_SHELL_TESTING)");
const thEndif = thText.lastIndexOf("#endif");
const thHook = thText.indexOf("MyGoZipShell_TestSetPolicyText");
check(thGuard >= 0 && thEndif > thGuard && thHook > thGuard && thHook < thEndif && thText.endsWith("#endif"), "all test hook definitions in test_hooks.cpp are wrapped in the MYGOZIP_SHELL_TESTING guard", thText.slice(0, 100));
const bridgeText = strippedSources.get("bridge.cpp") || "";
check(bridgeText.includes("#if defined(MYGOZIP_SHELL_TESTING)"), "bridge test capture hooks are behind MYGOZIP_SHELL_TESTING");

// Build script static audit (comments stripped by dropping full-line # lines).
const buildScriptText = fs.readFileSync(buildScript, "utf8");
const buildCodeLines = buildScriptText.split(NL).filter((l) => !l.trim().startsWith("#"));
const buildCode = buildCodeLines.join(NL);
const buildTokens = new Set((buildCode.match(/[A-Za-z_][A-Za-z0-9_-]*/g) || []).map((x) => x.toLowerCase()));
const forbiddenBuildTokens = ["hkcu", "signtool", "makeappx", "makemsix", "add-appxpackage", "certutil", "new-selfsignedcertificate", "spctl", "gatekeeper", "wine", "wine64"];
const badBuildTokens = forbiddenBuildTokens.filter((x) => buildTokens.has(x));
check(badBuildTokens.length === 0, "build script code has no HKCU/signing/packaging/certificate/Wine commands", badBuildTokens.join(","));
const buildCodeLower = buildCode.split(NL).join(" ").toLowerCase();
check(!buildCodeLower.includes("reg add") && !buildCodeLower.includes("reg.exe add"), "build script code has no reg add command");
check(!buildCode.includes("/Users/") && !buildCode.includes("HOME"), "build script does not hardcode a user home directory");

// --- Process / transcript safety checks --------------------------------
const forbiddenExecs = new Set(["wine", "wine64", "spctl", "codesign", "xattr", "reg", "reg.exe", "certutil", "signtool", "signtool.exe", "makeappx", "makemsix", "makensis", "powershell", "pwsh"]);
const badExecs = sortedUnique(invokedFiles.map((f) => path.basename(f).toLowerCase()).filter((b) => forbiddenExecs.has(b)));
check(badExecs.length === 0, "test harness never invokes Wine, signing, packaging, Gatekeeper, or registry tools", badExecs.join(","));
const executedFromWork = invokedFiles.filter((f) => path.resolve(f).startsWith(path.resolve(workRoot) + path.sep));
check(executedFromWork.length === 0, "test harness never executes any built artifact under tmp (ARM64 harness is build-only)", executedFromWork.join(","));
const badTranscripts = failTranscripts();
check(badTranscripts.length === 0, "no child transcript mentions HKCU, SDK signing/packaging, or certificate tools", badTranscripts.join(","));

// --- Final fixed-source recheck + provenance ---------------------------
if (gitWorktree) {
  const finalStatusRes = run("git-status-fixed-inputs-final", gitBin, ["status", "--porcelain", "--untracked-files=all", "--"].concat(fixedPaths), { cwd: root });
  check(finalStatusRes.status === 0 && finalStatusRes.stdout.trim().length === 0, "fixed committed cpp/generated inputs unchanged after test run", finalStatusRes.stdout.trim().slice(0, 300));
}

const artifactInfo = {};
for (const pair of [["prodDll", prodDll], ["prodSmoke", prodSmoke], ["testDll", testDll], ["testHarness", testExe]]) {
  if (fs.existsSync(pair[1])) {
    artifactInfo[pair[0]] = {
      path: path.relative(root, pair[1]),
      bytes: fs.statSync(pair[1]).size,
      sha256: sha256File(pair[1]),
    };
  }
}
const provenance = {
  test: "test-cross-toolchain.mjs",
  utc: new Date().toISOString(),
  host: { platform: process.platform, arch: process.arch, release: os.release(), hostname: os.hostname() },
  repository: { root, gitWorktree, head: headSha, headInfo, generatedHeaderLog: genLog },
  fixedInputs: { paths: fixedPaths, hashes: sourceHashes },
  toolchain: {
    bin: toolchainBin,
    root: tcRoot,
    realRoot: realTcRoot,
    compiler,
    compilerVersion,
    compilerTarget: dumpTarget,
    resourceDir,
    includePaths,
    archiveSha256: archiveSha || null,
    fileHashes: toolHashes,
  },
  artifacts: artifactInfo,
  arm64Executed: false,
  wineInvoked: false,
  checks: checkCount,
  failures,
  result: failures.length === 0 ? "PASS" : "FAIL",
};
fs.writeFileSync(path.join(workRoot, "provenance.json"), JSON.stringify(provenance, null, 2) + NL);

console.log("evidence=" + workRoot);
if (failures.length > 0) {
  console.log("FAILURES:");
  for (const f of failures) console.log("  - " + f);
  console.log("cross-toolchain checks=" + checkCount + " failures=" + failures.length + " RESULT: FAIL");
  process.exit(1);
}
console.log("cross-toolchain checks=" + checkCount + " failures=0 RESULT: PASS");
