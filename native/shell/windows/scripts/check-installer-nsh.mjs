#!/usr/bin/env node
// Static structural check for the uninstall cleanup hook material. NSIS is
// not installed on this host, so this is NOT a compile or runtime check.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const nshPath = process.argv[2] || path.join(here, "..", "installer.nsh");
const text = fs.readFileSync(nshPath, "utf8");
const errors = [];
function check(cond, message) {
  if (!cond) errors.push(message);
}
check(text.includes("!macro customUnInstallBefore"), "customUnInstallBefore macro missing");
const macroStarts = (text.match(/^\s*!macro\b/gm) || []).length;
const macroEnds = (text.match(/^\s*!macroend\b/gm) || []).length;
check(macroStarts === 1 && macroEnds === 1, "expected exactly one !macro/!macroend pair");
check(!/!macro\s+(customInstall|customUnInstall|customInit|customUnPage|customUnPageLeave)\b/.test(text) ||
  /!macro\s+customUnInstallBefore\b/.test(text), "only customUnInstallBefore should be defined");
// Only customUnInstallBefore is defined (no other macro names).
for (const m of text.matchAll(/^\s*!macro\s+([A-Za-z0-9_]+)/gm)) {
  check(m[1] === "customUnInstallBefore", "unexpected macro definition: " + m[1]);
}
check(text.includes('"$INSTDIR\\MyGoZip.exe" --mygozip-uninstall-integration'), "fixed app cleanup command line missing");
check(text.includes("nsExec::ExecToStack"), "nsExec::ExecToStack missing");
check(text.includes("StrCmp $0 \"0\""), "exit code check missing");
check(text.includes("/SD IDOK"), "silent message-box default answer missing");
const codeLines = text.split("\n").filter((line) => !/^\s*;/.test(line)).join("\n");
for (const forbidden of ["DeleteRegKey", "WriteRegStr", "RMDir /r", "Delete /r", "cmd.exe", "powershell", "UserChoice", "HKLM"]) {
  check(!codeLines.includes(forbidden), "forbidden token in cleanup hook: " + forbidden);
}
if (errors.length > 0) {
  console.error("FAIL: installer.nsh static checks");
  for (const e of errors) console.error("  - " + e);
  process.exit(1);
}
console.log("OK (static only, NSIS not compiled): " + nshPath);
