#!/usr/bin/env node
// Build-time identity consistency check: identity.json is the single source
// for the two stable CLSIDs. Fails when the generated table header (or the
// generated JSON wrapper, once present) carries a different value.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, "../../../..");
const identityPath = path.join(root, "native/shell/windows/identity.json");
const generatedHeader = path.join(root, "native/shell/generated/shell_menu_win.h");
const generatedJson = path.join(root, "native/shell/generated/shell-menu.json");

const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const raw = fs.readFileSync(identityPath, "utf8");
const identity = JSON.parse(raw);
const keys = Object.keys(identity).sort();
if (JSON.stringify(keys) !== JSON.stringify(["legacyContextMenuClsid", "modernExplorerCommandClsid", "schemaVersion"])) {
  throw new Error("identity.json keys must be exactly schemaVersion, legacyContextMenuClsid, modernExplorerCommandClsid");
}
if (identity.schemaVersion !== 1) throw new Error("identity schemaVersion must be 1");
for (const key of ["legacyContextMenuClsid", "modernExplorerCommandClsid"]) {
  if (!uuidRe.test(identity[key])) throw new Error("identity " + key + " must be a lowercase UUID");
}
if (identity.legacyContextMenuClsid === identity.modernExplorerCommandClsid) throw new Error("identity GUIDs must differ");

if (!fs.existsSync(generatedHeader)) {
  throw new Error("missing generated table header: native/shell/generated/shell_menu_win.h (run cmd/shellmanifest)");
}
const header = fs.readFileSync(generatedHeader, "utf8");
const expectedLegacy = 'inline constexpr char kLegacyContextMenuClsid[] = "' + identity.legacyContextMenuClsid + '";';
const expectedModern = 'inline constexpr char kModernExplorerCommandClsid[] = "' + identity.modernExplorerCommandClsid + '";';
if (!header.includes(expectedLegacy)) throw new Error("generated header legacy CLSID differs from identity.json");
if (!header.includes(expectedModern)) throw new Error("generated header modern CLSID differs from identity.json");

if (fs.existsSync(generatedJson)) {
  const wrapper = JSON.parse(fs.readFileSync(generatedJson, "utf8"));
  const wi = wrapper.payload && wrapper.payload.windowsIdentity;
  if (!wi || wi.schemaVersion !== 1 || wi.legacyContextMenuClsid !== identity.legacyContextMenuClsid || wi.modernExplorerCommandClsid !== identity.modernExplorerCommandClsid) {
    throw new Error("generated shell-menu.json windowsIdentity differs from identity.json");
  }
}
console.log("identity ok: " + identity.legacyContextMenuClsid + " / " + identity.modernExplorerCommandClsid);
