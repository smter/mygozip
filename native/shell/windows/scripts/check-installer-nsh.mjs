#!/usr/bin/env node
// Static structural check for the uninstall cleanup hook material. NSIS is
// not installed on this host, so this is NOT a compile or runtime check.
//
// The script is tokenized: comments (; / # / block comments) and quoted
// strings are excluded from code-token checks, so a comment or a quoted
// pseudo token cannot satisfy required real code (for example /SD IDOK must
// be unquoted tokens on the MessageBox command). Actual code tokens are
// restricted to a fixed whitelist for this material file; registry writes,
// direct exec/RMDir/delete commands and similar are rejected.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ALLOWED_WORDS = new Set([
  "!ifndef", "!define", "!macro", "!macroend", "!endif",
  "MYGOZIP_INSTALLER_NSH",
  "customUnInstallBefore",
  "nsExec::ExecToStack", "Pop", "$0", "$1", "StrCmp",
  "mygozip_integration_cleanup_ok", "mygozip_integration_cleanup_ok:",
  "DetailPrint", "MessageBox", "/SD", "IDOK",
]);
const MB_FLAGS_RE = /^MB_[A-Z0-9_]+(\|MB_[A-Z0-9_]+)*$/;
const FORBIDDEN_WORDS = new Set([
  "DeleteRegKey", "DeleteRegValue", "WriteRegStr", "WriteRegDWORD", "WriteRegBin",
  "WriteRegExpandStr", "Exec", "ExecWait", "ExecShell", "ShellExecute", "WinExec",
  "RMDir", "Delete", "File", "SetOutPath", "CopyFiles", "CreateDirectory",
  "Rename", "RenameOnReboot", "WriteUninstaller", "SetShellVarContext", "RequestExecutionLevel", "HKLM",
]);
const FORBIDDEN_TEXT = ["cmd.exe", "powershell", "add-appxpackage", "userchoice", "hklm"];
const FIXED_CLEANUP_COMMAND = '"$INSTDIR\\MyGoZip.exe" --mygozip-uninstall-integration';

export function tokenizeInstaller(text) {
  const tokens = [];
  let i = 0;
  let line = 1;
  const n = text.length;
  while (i < n) {
    const c = text[i];
    if (c === "\n") { tokens.push({ kind: "newline", value: "\n", line }); line += 1; i += 1; continue; }
    if (c === "\r") { i += 1; continue; }
    if (c === " " || c === "\t") { i += 1; continue; }
    if (c === ";" || c === "#") { while (i < n && text[i] !== "\n") i += 1; continue; }
    if (c === "/" && text[i + 1] === "*") {
      i += 2;
      while (i < n && !(text[i] === "*" && text[i + 1] === "/")) {
        if (text[i] === "\n") line += 1;
        i += 1;
      }
      if (i >= n) throw new Error("unterminated block comment at line " + line);
      i += 2;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") {
      const quote = c;
      const startLine = line;
      i += 1;
      let value = "";
      while (i < n && text[i] !== quote) {
        if (text[i] === "\n") line += 1;
        value += text[i];
        i += 1;
      }
      if (i >= n) throw new Error("unterminated string at line " + startLine);
      i += 1;
      tokens.push({ kind: "string", value, line: startLine });
      continue;
    }
    const start = i;
    while (i < n && !/[\s"'`]/.test(text[i])) {
      if (text[i] === ";" || text[i] === "#") break;
      if (text[i] === "/" && text[i + 1] === "*") break;
      i += 1;
    }
    if (i === start) { i += 1; continue; }
    tokens.push({ kind: "word", value: text.slice(start, i), line });
  }
  return tokens;
}

function splitLines(tokens) {
  const lines = [];
  let current = [];
  for (const token of tokens) {
    if (token.kind === "newline") {
      if (current.length > 0) { lines.push(current); current = []; }
    } else {
      current.push(token);
    }
  }
  if (current.length > 0) lines.push(current);
  return lines.map((line) => ({
    line: line[0].line,
    words: line.filter((t) => t.kind === "word").map((t) => t.value),
    strings: line.filter((t) => t.kind === "string").map((t) => t.value),
    all: line,
  }));
}

export function analyzeInstallerNsh(text) {
  const errors = [];
  if (typeof text !== "string" || text.trim().length === 0) return { ok: false, errors: ["empty script"] };
  let tokens;
  try {
    tokens = tokenizeInstaller(text);
  } catch (err) {
    return { ok: false, errors: ["tokenize: " + err.message] };
  }
  const lines = splitLines(tokens);
  const lineWhere = (pred) => lines.findIndex(pred);
  const wordTokens = tokens.filter((t) => t.kind === "word");
  const stringTokens = tokens.filter((t) => t.kind === "string");

  // Token-level safety: forbidden words (case-insensitive) and forbidden text
  // inside either code tokens or quoted strings.
  for (const token of wordTokens) {
    const lower = token.value.toLowerCase();
    if (FORBIDDEN_WORDS.has(token.value) || FORBIDDEN_WORDS.has(lower)) {
      errors.push("forbidden code token at line " + token.line + ": " + token.value);
    } else if (!ALLOWED_WORDS.has(token.value) && !MB_FLAGS_RE.test(token.value)) {
      errors.push("unexpected code token at line " + token.line + ": " + token.value);
    }
    for (const bad of FORBIDDEN_TEXT) {
      if (lower.includes(bad)) errors.push("forbidden token text at line " + token.line + ": " + bad);
    }
  }
  for (const token of stringTokens) {
    const lower = token.value.toLowerCase();
    for (const bad of FORBIDDEN_TEXT) {
      if (lower.includes(bad)) errors.push("forbidden text inside string at line " + token.line + ": " + bad);
    }
  }

  // Header guard and the single macro pair.
  const existing = (words) => lineWhere((l) => JSON.stringify(l.words) === JSON.stringify(words) && l.strings.length === 0) >= 0;
  if (!existing(["!ifndef", "MYGOZIP_INSTALLER_NSH"])) errors.push("missing !ifndef MYGOZIP_INSTALLER_NSH");
  if (!existing(["!define", "MYGOZIP_INSTALLER_NSH"])) errors.push("missing !define MYGOZIP_INSTALLER_NSH");
  if (!existing(["!endif"])) errors.push("missing !endif");
  const macroLines = lines.filter((l) => l.words.includes("!macro"));
  if (macroLines.length !== 1 || JSON.stringify(macroLines[0].words) !== JSON.stringify(["!macro", "customUnInstallBefore"]) || macroLines[0].strings.length !== 0) {
    errors.push("expected exactly one !macro customUnInstallBefore");
  }
  const macroEndLines = lines.filter((l) => l.words.includes("!macroend"));
  if (macroEndLines.length !== 1 || JSON.stringify(macroEndLines[0].words) !== JSON.stringify(["!macroend"]) || macroEndLines[0].strings.length !== 0) {
    errors.push("expected exactly one !macroend");
  }
  const macroIndex = lineWhere((l) => l.words[0] === "!macro");
  const macroEndIndex = lineWhere((l) => l.words[0] === "!macroend");
  if (macroIndex < 0 || macroEndIndex < 0 || macroEndIndex <= macroIndex) {
    errors.push("macro body is not delimited");
  } else {
    // Only preprocessor guard lines may sit outside the macro body.
    for (let i = 0; i < lines.length; i += 1) {
      const first = lines[i].words[0];
      const isPreprocessor = first === "!ifndef" || first === "!define" || first === "!macro" || first === "!macroend" || first === "!endif";
      if (!isPreprocessor && (i < macroIndex || i > macroEndIndex)) {
        errors.push("code line outside customUnInstallBefore macro at line " + lines[i].line);
      }
    }
  }

  // Fixed cleanup command via nsExec::ExecToStack, with Pop $0/$1.
  const nsExecLine = lineWhere((l) => l.words.includes("nsExec::ExecToStack"));
  if (nsExecLine < 0) {
    errors.push("missing code execution of nsExec::ExecToStack");
  } else {
    const matched = lines.filter((l) => l.words.includes("nsExec::ExecToStack"));
    if (matched.length !== 1) errors.push("expected exactly one nsExec::ExecToStack line");
    const l = lines[nsExecLine];
    if (JSON.stringify(l.words) !== JSON.stringify(["nsExec::ExecToStack"]) || l.strings.length !== 1 || l.strings[0] !== FIXED_CLEANUP_COMMAND) {
      errors.push("nsExec::ExecToStack must execute exactly the fixed command " + FIXED_CLEANUP_COMMAND);
    }
  }
  const pop0 = lineWhere((l) => JSON.stringify(l.words) === JSON.stringify(["Pop", "$0"]) && l.strings.length === 0);
  const pop1 = lineWhere((l) => JSON.stringify(l.words) === JSON.stringify(["Pop", "$1"]) && l.strings.length === 0);
  if (pop0 < 0) errors.push("missing Pop $0");
  if (pop1 < 0) errors.push("missing Pop $1");

  // Exit-code comparison and its target label.
  const strCmpLine = lineWhere((l) => l.words[0] === "StrCmp");
  let labelTarget = "";
  if (strCmpLine < 0) {
    errors.push("missing StrCmp exit-code check");
  } else {
    const l = lines[strCmpLine];
    if (l.words.length !== 3 || l.words[0] !== "StrCmp" || l.words[1] !== "$0" || l.strings.length !== 1 || l.strings[0] !== "0") {
      errors.push("StrCmp must compare $0 with \"0\" to a label");
    } else {
      labelTarget = l.words[2];
      if (!existing([labelTarget + ":"])) errors.push("StrCmp target label missing: " + labelTarget);
    }
  }
  if (nsExecLine >= 0 && pop0 >= 0 && pop1 >= 0 && strCmpLine >= 0) {
    if (!(nsExecLine < pop0 && pop0 < pop1 && pop1 < strCmpLine)) {
      errors.push("expected order: nsExec::ExecToStack, Pop $0, Pop $1, StrCmp");
    }
  }

  // DetailPrint lines carry exactly one message string and no code flags.
  for (const l of lines.filter((x) => x.words[0] === "DetailPrint")) {
    if (l.words.length !== 1 || l.strings.length !== 1) errors.push("DetailPrint must have exactly one string argument at line " + l.line);
  }

  // MessageBox must carry real unquoted /SD IDOK tokens (and a message string).
  const messageBoxIndex = lineWhere((l) => l.words[0] === "MessageBox");
  if (messageBoxIndex < 0) {
    errors.push("missing MessageBox failure warning");
  } else {
    const l = lines[messageBoxIndex];
    if (l.strings.length !== 1) errors.push("MessageBox must contain exactly one message string");
    const flags = l.words.slice(1);
    let sdIndex = flags.indexOf("/SD");
    if (sdIndex < 0 || flags[sdIndex + 1] !== "IDOK") {
      errors.push("MessageBox must contain unquoted /SD IDOK tokens (comments/quoted text do not count)");
      sdIndex = -1;
    }
    const mbFlags = flags.filter((w) => w !== "/SD" && w !== "IDOK");
    if (mbFlags.length === 0 || !mbFlags.every((w) => MB_FLAGS_RE.test(w))) {
      errors.push("MessageBox flags must be MB_* options");
    }
    if (strCmpLine >= 0 && messageBoxIndex <= strCmpLine) errors.push("MessageBox failure warning must follow StrCmp");
    // /SD and IDOK may only appear on the MessageBox line.
    for (const li of lines) {
      if (li !== l && (li.words.includes("/SD") || li.words.includes("IDOK"))) {
        errors.push("/SD or IDOK outside the MessageBox command at line " + li.line);
      }
    }
  }
  if (labelTarget && messageBoxIndex >= 0) {
    const labelIndex = lineWhere((l) => l.words[0] === labelTarget + ":");
    if (labelIndex >= 0 && labelIndex <= messageBoxIndex) errors.push("StrCmp target label must follow the failure warning");
  }
  return { ok: errors.length === 0, errors };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const nshPath = process.argv[2] || path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "installer.nsh");
  let text;
  try {
    text = fs.readFileSync(nshPath, "utf8");
  } catch (err) {
    console.error("FAIL: cannot read " + nshPath + ": " + err.message);
    process.exit(1);
  }
  const result = analyzeInstallerNsh(text);
  if (!result.ok) {
    console.error("FAIL: installer.nsh static checks");
    for (const e of result.errors) console.error("  - " + e);
    process.exit(1);
  }
  console.log("OK (static only, NSIS not compiled): " + nshPath);
}
