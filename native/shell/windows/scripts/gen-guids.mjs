#!/usr/bin/env node
// Generates guids.h from the single stable Windows identity file.
// Test harnesses use these GUID constants to call DllGetClassObject; the DLL
// itself consumes the same GUIDs through native/shell/generated (which the
// generator derives from identity.json). Build runs check-identity.mjs to
// reject any drift.
import fs from "node:fs";
import path from "node:path";

const identityPath = process.argv[2];
const outPath = process.argv[3];
if (!identityPath || !outPath) {
  console.error("usage: gen-guids.mjs <identity.json> <out guids.h>");
  process.exit(2);
}
const identity = JSON.parse(fs.readFileSync(identityPath, "utf8"));
const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

function bytes(uuid) {
  const hex = uuid.replace(/-/g, "");
  const d1 = parseInt(hex.slice(0, 8), 16);
  const d2 = parseInt(hex.slice(8, 12), 16);
  const d3 = parseInt(hex.slice(12, 16), 16);
  const d4 = [];
  for (let i = 16; i < 32; i += 2) d4.push(parseInt(hex.slice(i, i + 2), 16));
  return { d1, d2, d3, d4 };
}
function hex(n, width) {
  return "0x" + n.toString(16).padStart(width, "0");
}
function struct(uuid) {
  const b = bytes(uuid);
  return "{" + hex(b.d1, 8) + ", " + hex(b.d2, 4) + ", " + hex(b.d3, 4) + ", {" + b.d4.map((x) => hex(x, 2)).join(", ") + "}}";
}
if (identity.schemaVersion !== 1) throw new Error("identity schemaVersion must be 1");
for (const key of ["legacyContextMenuClsid", "modernExplorerCommandClsid"]) {
  if (!uuidRe.test(identity[key])) throw new Error("identity " + key + " is not a lowercase UUIDv4: " + identity[key]);
}
if (identity.legacyContextMenuClsid === identity.modernExplorerCommandClsid) throw new Error("identity GUIDs must differ");

const text = [
  "// Code generated from native/shell/windows/identity.json; DO NOT EDIT.",
  "#pragma once",
  "#include <guiddef.h>",
  "namespace mygozip { namespace shell {",
  "inline constexpr GUID kLegacyContextMenuClsidGuid = " + struct(identity.legacyContextMenuClsid) + ";",
  "inline constexpr GUID kModernExplorerCommandClsidGuid = " + struct(identity.modernExplorerCommandClsid) + ";",
  "inline constexpr wchar_t kLegacyContextMenuClsidBraced[] = L\"{" + identity.legacyContextMenuClsid + "}\";",
  "inline constexpr wchar_t kModernExplorerCommandClsidBraced[] = L\"{" + identity.modernExplorerCommandClsid + "}\";",
  "} }  // namespace mygozip::shell",
  "",
].join("\n");
fs.mkdirSync(path.dirname(outPath), { recursive: true });
fs.writeFileSync(outPath, text);
console.log("wrote " + outPath);
