#!/usr/bin/env node
// TEST-ONLY fixture generator for the Windows native shell tests.
//
// Mirrors the schema of task-153's native/shell/generated/shell_menu_win.h by
// reading the real source-of-truth inputs (command IDs in
// internal/shellbridge/shellbridge.go, labels in internal/ui/messages.go,
// open types in internal/archive/catalog.go, readable extensions in
// internal/ui/commands.go) and the approved selection/placeholder metadata
// from tmp/shell-manifest-generator/CONTRACT.md. The output lives under
// tmp/windows-native-shell/fixture and is never part of a production build
// (production compiles native/shell/generated/shell_menu_win.h directly and
// fails if it is missing).
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, "../../../..");
const outPath = process.argv[2] || path.join(root, "tmp/windows-native-shell/fixture/fixture_shell_menu_win.h");

function read(rel) {
  return fs.readFileSync(path.join(root, rel), "utf8");
}

// --- 20 command IDs, order, legacy flag, params kind (shellbridge.go) ---
const shellbridge = read("internal/shellbridge/shellbridge.go");
const listStart = shellbridge.indexOf("var shellCommands = []CommandSpec{");
if (listStart < 0) throw new Error("shellCommands list not found");
const listEnd = shellbridge.indexOf("\n}", listStart);
const listBlock = shellbridge.slice(listStart, listEnd);
const registry = read("internal/command/registry.go");
const idConsts = new Map();
for (const m of registry.matchAll(/^\s*(ID[A-Za-z0-9]+)\s+ID\s*=\s*"([^"]+)"/gm)) idConsts.set(m[1], m[2]);
const rawCommands = [...listBlock.matchAll(/\{ID:\s*(?:"([^"]+)"|string\(command\.(ID[A-Za-z0-9]+)\))(?:,\s*LegacyOnly:\s*(true))?(?:,\s*Params:\s*(ParamsNone|ParamsOpenType))?\}/g)].map((m) => {
  const id = m[1] || idConsts.get(m[2]);
  if (!id) throw new Error("cannot resolve command ID for " + (m[1] || m[2]));
  return { id, legacyOnly: m[3] === "true", params: m[4] === "ParamsOpenType" ? "openType" : "none" };
});
if (rawCommands.length !== 20) throw new Error("expected 20 shell commands, got " + rawCommands.length);
if (new Set(rawCommands.map((c) => c.id)).size !== 20) throw new Error("duplicate shell command IDs");

// --- UI labels {zh, en} in internal/ui/messages.go ---
const messages = read("internal/ui/messages.go");
const labels = new Map();
const labelRe = /^\s*"cmd\.([^"]+)":\s*\{("(?:[^"\\]|\\.)*"),\s*("(?:[^"\\]|\\.)*")\},?\s*$/gm;
for (const m of messages.matchAll(labelRe)) {
  labels.set(m[1], { zh: JSON.parse(m[2]), en: JSON.parse(m[3]) });
}
// Mirror internal/ui/shelllabels.go: the .7z/.zip andShare presets reuse the
// corresponding dynamic Add-to label template (not the dialog label).
labels.set("archive.create.7z.andShare", labels.get("archive.create.7z"));
labels.set("archive.create.zip.andShare", labels.get("archive.create.zip"));
for (const c of rawCommands) {
  if (!labels.has(c.id)) throw new Error("missing UI label for " + c.id);
}

// --- Open types (catalog order + verified flag), UI labels ---
const catalog = read("internal/archive/catalog.go");
const openStart = catalog.indexOf("func OpenTypes() []OpenType {");
const openEnd = catalog.indexOf("\n}", openStart);
const openBlock = catalog.slice(openStart, openEnd);
const openTypeMeta = [...openBlock.matchAll(/\{Value:\s*"((?:[^"\\]|\\.)*)"[^}]*?Verified:\s*(true|false)/g)].map((m) => ({
  value: JSON.parse('"' + m[1] + '"'),
  verified: m[2] === "true",
}));
if (openTypeMeta.length !== 8) throw new Error("expected 8 open types, got " + openTypeMeta.length);
const openLabelKeys = { "": "sub.openWith.auto", "*": "sub.openWith.star", "#": "sub.openWith.hash", "#:e": "sub.openWith.hashExt", "7z": "sub.openWith.7z", zip: "sub.openWith.zip", cab: "sub.openWith.cab", rar: "sub.openWith.rar" };
const openTypes = openTypeMeta.map((o) => {
  const key = openLabelKeys[o.value];
  if (!key) throw new Error("no openType label key for " + JSON.stringify(o.value));
  const m = messages.match(new RegExp('"' + key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + '":\\s*\\{("(?:[^"\\\\]|\\\\.)*"),\\s*("(?:[^"\\\\]|\\\\.)*")\\}'));
  if (!m) throw new Error("missing openType label " + key);
  return { value: o.value, verified: o.verified, zh: JSON.parse(m[1]), en: JSON.parse(m[2]) };
});

// --- readable extensions (internal/ui/commands.go archiveExtensions) ---
const uiCommands = read("internal/ui/commands.go");
const extMatch = uiCommands.match(/func archiveExtensions\(\) \[\]string \{\s*return \[\]string\{([^}]*)\}/);
if (!extMatch) throw new Error("archiveExtensions not found");
const readableExtensions = [...extMatch[1].matchAll(/"([^"]+)"/g)].map((m) => m[1]);
if (readableExtensions.length === 0) throw new Error("no readable extensions");

// --- stable Windows identity (read-only) ---
const identity = JSON.parse(read("native/shell/windows/identity.json"));
if (identity.schemaVersion !== 1) throw new Error("unexpected identity schemaVersion");

// --- groups / selection / label arguments (approved generator contract) ---
const groups = [
  { id: "openTest", order: 1, separatorBefore: false, en: "Open and test", zh: "打开与测试" },
  { id: "extract", order: 2, separatorBefore: true, en: "Extract", zh: "解压" },
  { id: "addShare", order: 3, separatorBefore: true, en: "Add and share", zh: "添加与分享" },
  { id: "verify", order: 4, separatorBefore: true, en: "Verify", zh: "校验" },
  { id: "legacyExtras", order: 5, separatorBefore: true, en: "Legacy extras", zh: "兼容旧版额外项" },
];
const groupById = new Map(groups.map((g) => [g.id, g]));
const groupOf = (id) => {
  if (id === "archive.open" || id === "archive.test") return "openTest";
  if (["archive.extract", "archive.extract.here", "archive.extract.smart", "archive.extract.to"].includes(id)) return "extract";
  if (id.startsWith("archive.create")) return "addShare";
  if (["archive.hash.crc32", "archive.hash.crc64", "archive.hash.sha1", "archive.hash.sha256", "archive.hash.all"].includes(id)) return "verify";
  if (["archive.openWith", "archive.hash.sha256ToFile", "archive.test.checksum"].includes(id)) return "legacyExtras";
  throw new Error("no group for " + id);
};
const selectionOf = (id) => {
  if (["archive.test", "archive.extract", "archive.extract.smart", "archive.extract.to"].includes(id)) return "AllArchives";
  if (id === "archive.extract.here" || id === "archive.openWith") return "SingleArchive";
  if (id === "archive.hash.sha256ToFile" || id === "archive.test.checksum") return "SingleRegularFile";
  return "Any";
};
const labelArgumentOf = (id) => {
  if (id === "archive.extract.to") return "ArchiveBase";
  if (["archive.create.7z", "archive.create.zip", "archive.create.7z.andShare", "archive.create.zip.andShare"].includes(id)) return "SelectionBase";
  return "None";
};
const fallbackOf = (id) => {
  if (id === "archive.extract.to") return { en: "multiple archives", zh: "多个归档" };
  if (labelArgumentOf(id) === "SelectionBase") return { en: "Archive", zh: "归档" };
  return { en: "", zh: "" };
};

// --- order commands by group order, preserving declaration order within group ---
const ordered = rawCommands
  .map((c, idx) => ({ ...c, idx, group: groupOf(c.id) }))
  .sort((a, b) => groupById.get(a.group).order - groupById.get(b.group).order || a.idx - b.idx);
const commands = ordered.map((c, i) => {
  const label = labels.get(c.id);
  const fallback = fallbackOf(c.id);
  return {
    id: c.id,
    group: c.group,
    order: i + 1,
    legacyOnly: c.legacyOnly,
    params: c.params,
    selection: selectionOf(c.id),
    labelArgument: labelArgumentOf(c.id),
    fallback,
    runtimeGated: true,
    zh: label.zh,
    en: label.en,
  };
});

// placeholder sanity: exactly one %s iff labelArgument != None
for (const c of commands) {
  const countEn = c.en.split("%s").length - 1;
  const countZh = c.zh.split("%s").length - 1;
  const want = c.labelArgument === "None" ? 0 : 1;
  if (countEn !== want || countZh !== want) throw new Error("placeholder mismatch for " + c.id);
}

const canonical = JSON.stringify({ schemaVersion: 1, commands, openTypes, readableExtensions, identity });
const manifestVersion = "sha256:" + crypto.createHash("sha256").update(canonical).digest("hex");

function cpp(s) {
  let out = '"';
  for (const b of Buffer.from(s, "utf8")) {
    if (b === 0x22) out += '\\"';
    else if (b === 0x5c) out += "\\\\";
    else if (b >= 0x20 && b <= 0x7e) out += String.fromCharCode(b);
    else out += "\\" + b.toString(8).padStart(3, "0");
  }
  return out + '"';
}

const lines = [];
lines.push("// TEST-ONLY fixture generated by native/shell/windows/scripts/gen-fixture.mjs.");
lines.push("// Mirrors the task-153 native/shell/generated/shell_menu_win.h schema; NOT a production table.");
lines.push("#ifndef MYGOZIP_SHELL_GENERATED_SHELL_MENU_WIN_H");
lines.push("#define MYGOZIP_SHELL_GENERATED_SHELL_MENU_WIN_H");
lines.push("#include <cstddef>");
lines.push("#include <cstdint>");
lines.push("namespace mygozip { namespace shell {");
lines.push('inline constexpr char kManifestVersion[] = ' + cpp(manifestVersion) + ";");
lines.push("inline constexpr int kSchemaVersion = 1;");
lines.push("inline constexpr int kTokenVersion = 1;");
lines.push("inline constexpr int kMaxTokenASCII = 24000;");
lines.push("inline constexpr int kMaxPayloadBytes = 18000;");
lines.push("inline constexpr int kMaxPaths = 512;");
lines.push("inline constexpr int kMaxPathBytes = 4096;");
lines.push("inline constexpr int kMaxTotalPathBytes = 16384;");
lines.push("inline constexpr int kPolicyVersion = 1;");
lines.push("inline constexpr int kMaxPolicyBytes = 4096;");
lines.push("inline constexpr char kLegacyContextMenuClsid[] = " + cpp(identity.legacyContextMenuClsid) + ";");
lines.push("inline constexpr char kModernExplorerCommandClsid[] = " + cpp(identity.modernExplorerCommandClsid) + ";");
lines.push("struct LocalizedLabel { const char* en; const char* zh_hans; };");
lines.push("enum class SelectionPredicate : std::uint8_t { Any, AllArchives, SingleArchive, SingleRegularFile };");
lines.push("enum class LabelArgument : std::uint8_t { None, ArchiveBase, SelectionBase };");
lines.push("enum class ParamKind : std::uint8_t { None, OpenType };");
lines.push("struct Group { const char* id; int order; bool separator_before; LocalizedLabel label; };");
lines.push("struct Command { const char* id; const char* group; int order; bool legacy_only; ParamKind params; SelectionPredicate selection; LabelArgument label_argument; LocalizedLabel label_fallback; bool runtime_gated; LocalizedLabel label; };");
lines.push("struct OpenType { const char* value; const char* format; bool verified; bool runtime_gated; LocalizedLabel label; };");
lines.push("struct Surface { const char* id; bool legacy_extras_allowed; };");
lines.push("inline constexpr Group kGroups[] = {");
for (const g of groups) {
  lines.push("  {" + cpp(g.id) + ", " + g.order + ", " + (g.separatorBefore ? "true" : "false") + ", {" + cpp(g.en) + ", " + cpp(g.zh) + "}},");
}
lines.push("};");
lines.push("inline constexpr std::size_t kGroupCount = sizeof(kGroups) / sizeof(kGroups[0]);");
lines.push("inline constexpr Command kCommands[] = {");
for (const c of commands) {
  lines.push(
    "  {" + cpp(c.id) + ", " + cpp(c.group) + ", " + c.order + ", " + (c.legacyOnly ? "true" : "false") + ", ParamKind::" + c.params.replace(/^./, (x) => x.toUpperCase()) + ", SelectionPredicate::" + c.selection + ", LabelArgument::" + c.labelArgument + ", {" + cpp(c.fallback.en) + ", " + cpp(c.fallback.zh) + "}, " + (c.runtimeGated ? "true" : "false") + ", {" + cpp(c.en) + ", " + cpp(c.zh) + "}},"
  );
}
lines.push("};");
lines.push("inline constexpr std::size_t kCommandCount = 20;");
lines.push("inline constexpr OpenType kOpenTypes[] = {");
for (const o of openTypes) {
  lines.push("  {" + cpp(o.value) + ", " + cpp("") + ", " + (o.verified ? "true" : "false") + ", true, {" + cpp(o.en) + ", " + cpp(o.zh) + "}},");
}
lines.push("};");
lines.push("inline constexpr std::size_t kOpenTypeCount = 8;");
lines.push("inline constexpr Surface kSurfaces[] = {");
for (const s of ["win10.legacy", "win11.modern", "mac.finder"]) {
  lines.push("  {" + cpp(s) + ", true},");
}
lines.push("};");
lines.push("inline constexpr std::size_t kSurfaceCount = 3;");
lines.push("inline constexpr const char* kReadableExtensions[] = {");
for (const e of readableExtensions) lines.push("  " + cpp(e) + ",");
lines.push("};");
lines.push("inline constexpr std::size_t kReadableExtensionCount = " + readableExtensions.length + ";");
lines.push("#define MYGOZIP_SHELL_MANIFEST_GENERATED 1");
lines.push("} }  // namespace mygozip::shell");
lines.push("#endif  // MYGOZIP_SHELL_GENERATED_SHELL_MENU_WIN_H");

fs.mkdirSync(path.dirname(outPath), { recursive: true });
fs.writeFileSync(outPath, lines.join("\n") + "\n");
console.log(JSON.stringify({ outPath, commands: commands.length, openTypes: openTypes.length, readableExtensions: readableExtensions.length, manifestVersion }, null, 2));
