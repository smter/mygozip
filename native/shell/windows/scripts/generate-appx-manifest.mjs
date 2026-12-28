#!/usr/bin/env node
// Generates the fixed-argument sparse MSIX manifest for the Windows 11 modern
// IExplorerCommand from AppxManifest.xml.in. The modern CLSID is read from
// identity.json only (never a CLI argument). Values are bounded, validated and
// XML-escaped; this script does not run MakeAppx, SignTool, Add-AppxPackage,
// or touch any certificate/registry.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const defaultTemplate = path.join(here, "..", "AppxManifest.xml.in");
const defaultIdentity = path.join(here, "..", "identity.json");

const IDENTITY_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$/;
const APPLICATION_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const VERSION_RE = /^(\d{1,5})\.(\d{1,5})\.(\d{1,5})\.(\d{1,5})$/;
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

function xmlEscape(value) {
  return value.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;").replace(/'/g, "&apos;");
}

function checkText(name, value, min, max) {
  if (typeof value !== "string") throw new Error(name + " must be a string");
  if (value.length < min || value.length > max) throw new Error(name + " length must be " + min + ".." + max);
  for (const ch of value) {
    const code = ch.codePointAt(0);
    if (code < 0x20 || code === 0x7f) throw new Error(name + " contains a control character");
  }
  return value;
}

export function loadIdentity(identityPath = defaultIdentity) {
  const identity = JSON.parse(fs.readFileSync(identityPath, "utf8"));
  const keys = Object.keys(identity).sort();
  if (JSON.stringify(keys) !== JSON.stringify(["legacyContextMenuClsid", "modernExplorerCommandClsid", "schemaVersion"])) {
    throw new Error("identity.json keys are not the approved schema");
  }
  if (identity.schemaVersion !== 1) throw new Error("identity schemaVersion must be 1");
  if (!UUID_RE.test(identity.modernExplorerCommandClsid) || !UUID_RE.test(identity.legacyContextMenuClsid)) {
    throw new Error("identity GUIDs must be lowercase UUIDv4 values");
  }
  if (identity.legacyContextMenuClsid === identity.modernExplorerCommandClsid) throw new Error("identity GUIDs must differ");
  return identity;
}

export function generateManifest(params, identity, templatePath = defaultTemplate) {
  const template = fs.readFileSync(templatePath, "utf8");
  const identityName = params.identityName;
  if (!identityName || !IDENTITY_NAME_RE.test(identityName)) throw new Error("identityName must match " + IDENTITY_NAME_RE);
  const applicationId = params.applicationId;
  if (!applicationId || !APPLICATION_ID_RE.test(applicationId)) throw new Error("applicationId must match " + APPLICATION_ID_RE);
  const version = params.version;
  const m = VERSION_RE.exec(version || "");
  if (!m) throw new Error("version must be four numeric parts a.b.c.d");
  for (let i = 1; i <= 4; i += 1) {
    if (Number(m[i]) > 65535) throw new Error("version parts must be 0..65535");
  }
  const publisher = checkText("publisher", params.publisher, 1, 256);
  if (publisher.trim() !== publisher || publisher.length === 0) throw new Error("publisher must be a non-empty trimmed string");
  const displayName = checkText("displayName", params.displayName || "MyGoZip", 1, 256);
  const publisherDisplayName = checkText("publisherDisplayName", params.publisherDisplayName || displayName, 1, 256);
  if (!identity || !UUID_RE.test(identity.modernExplorerCommandClsid)) throw new Error("identity modern CLSID invalid");

  const replacements = {
    "{{IDENTITY_NAME}}": xmlEscape(identityName),
    "{{PUBLISHER}}": xmlEscape(publisher),
    "{{VERSION}}": version,
    "{{APPLICATION_ID}}": xmlEscape(applicationId),
    "{{DISPLAY_NAME}}": xmlEscape(displayName),
    "{{PUBLISHER_DISPLAY_NAME}}": xmlEscape(publisherDisplayName),
    "{{MODERN_EXPLORER_COMMAND_CLSID}}": identity.modernExplorerCommandClsid,
  };
  let out = template;
  for (const [token, value] of Object.entries(replacements)) {
    out = out.split(token).join(value);
  }
  if (/\{\{[A-Z0-9_]+\}\}/.test(out)) throw new Error("unreplaced template placeholder remains");
  return out;
}

export function parseArgs(argv) {
  const args = { identityFile: defaultIdentity, templateFile: defaultTemplate };
  const map = { "--identity-name": "identityName", "--publisher": "publisher", "--version": "version", "--application-id": "applicationId", "--display-name": "displayName", "--publisher-display-name": "publisherDisplayName", "--out": "out", "--identity-file": "identityFile", "--template": "templateFile" };
  for (let i = 0; i < argv.length; i += 2) {
    const key = map[argv[i]];
    if (!key || i + 1 >= argv.length) throw new Error("unknown or incomplete argument: " + argv[i]);
    args[key] = argv[i + 1];
  }
  if (!args.out) throw new Error("--out is required");
  for (const required of ["identityName", "publisher", "version", "applicationId"]) {
    if (!args[required]) throw new Error("--" + required.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase()) + " is required");
  }
  return args;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const args = parseArgs(process.argv.slice(2));
    const identity = loadIdentity(args.identityFile);
    const manifest = generateManifest(args, identity, args.templateFile);
    fs.mkdirSync(path.dirname(path.resolve(args.out)), { recursive: true });
    fs.writeFileSync(args.out, manifest);
    console.log("wrote " + args.out + " (modern CLSID " + identity.modernExplorerCommandClsid + ")");
  } catch (err) {
    console.error("FAIL: " + err.message);
    process.exit(1);
  }
}
