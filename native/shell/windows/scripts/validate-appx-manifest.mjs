#!/usr/bin/env node
// Static validator for a generated sparse MSIX manifest. It parses the XML
// (well-formedness, entities, duplicate attributes), enforces the fixed
// MyGoZip modern-context-menu schema, rejects unsafe/extra features (file
// associations, url schemes, background item types, legacy CLSID, path
// escapes, leftover placeholders, other extensions/capabilities) and checks
// that the COM CLSID matches native/shell/windows/identity.json.
//
// It is a static check only: it does not prove that MakeAppx/SignTool accept
// the package, that the package is signed, or that Explorer shows the menu on
// real Windows. Those remain unverified here.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const defaultIdentity = path.join(here, "..", "identity.json");

const NS = {
  "": "http://schemas.microsoft.com/appx/manifest/foundation/windows10",
  uap: "http://schemas.microsoft.com/appx/manifest/uap/windows10",
  uap10: "http://schemas.microsoft.com/appx/manifest/uap/windows10/10",
  rescap: "http://schemas.microsoft.com/appx/manifest/foundation/windows10/restrictedcapabilities",
  com: "http://schemas.microsoft.com/appx/manifest/com/windows10",
  desktop4: "http://schemas.microsoft.com/appx/manifest/desktop/windows10/4",
  desktop5: "http://schemas.microsoft.com/appx/manifest/desktop/windows10/5",
};

const ALLOWED_ELEMENTS = new Set([
  "Package", "Identity", "Properties", "DisplayName", "PublisherDisplayName", "Logo", "uap10:AllowExternalContent",
  "Resources", "Resource", "Dependencies", "TargetDeviceFamily", "Capabilities", "rescap:Capability",
  "Applications", "Application", "uap:VisualElements", "Extensions",
  "com:Extension", "com:ComServer", "com:SurrogateServer", "com:Class",
  "desktop4:Extension", "desktop4:FileExplorerContextMenus", "desktop5:ItemType", "desktop5:Verb",
]);

const IDENTITY_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{2,49}$/;
const APPLICATION_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const VERSION_RE = /^(\d{1,5})\.(\d{1,5})\.(\d{1,5})\.(\d{1,5})$/;

class XmlError extends Error {}
function decodeEntities(text) {
  let out = "";
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i];
    if (ch !== "&") {
      out += ch;
      continue;
    }
    const end = text.indexOf(";", i);
    if (end < 0) throw new XmlError("unterminated entity");
    const entity = text.slice(i + 1, end);
    const named = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'" };
    if (Object.prototype.hasOwnProperty.call(named, entity)) {
      out += named[entity];
    } else if (/^#x[0-9a-fA-F]+$/.test(entity) || /^#[0-9]+$/.test(entity)) {
      const cp = entity[1] === "x" ? parseInt(entity.slice(2), 16) : parseInt(entity.slice(1), 10);
      if (!Number.isFinite(cp) || cp <= 0 || cp > 0x10ffff) throw new XmlError("invalid character reference");
      out += String.fromCodePoint(cp);
    } else {
      throw new XmlError("unknown entity &" + entity + ";");
    }
    i = end;
  }
  return out;
}
function checkXmlChars(text) {
  for (const ch of text) {
    const cp = ch.codePointAt(0);
    if ((cp < 0x20 && cp !== 0x09 && cp !== 0x0a && cp !== 0x0d) || cp === 0xfffe || cp === 0xffff) throw new XmlError("invalid XML character");
  }
}

// Small strict parser for the element/attribute subset used by Appx manifests.
export function parseXml(xml) {
  let s = xml;
  if (s.charCodeAt(0) === 0xfeff) throw new XmlError("BOM not allowed");
  checkXmlChars(s);
  let pos = 0;
  function skipWs() { while (pos < s.length && /\s/.test(s[pos])) pos += 1; }
  function parseName() {
    const m = /^[A-Za-z_][A-Za-z0-9._:-]*/.exec(s.slice(pos));
    if (!m) throw new XmlError("invalid name at " + pos);
    pos += m[0].length;
    return m[0];
  }
  function parseElement() {
    if (s[pos] !== "<") throw new XmlError("expected <");
    pos += 1;
    const name = parseName();
    const attrs = {};
    for (;;) {
      skipWs();
      if (s.startsWith("/>", pos)) { pos += 2; return { name, attrs, children: [], text: "" }; }
      if (s[pos] === ">") { pos += 1; break; }
      const attrName = parseName();
      skipWs();
      if (s[pos] !== "=") throw new XmlError("expected = after attribute " + attrName);
      pos += 1;
      skipWs();
      const quote = s[pos];
      if (quote !== '"' && quote !== "'") throw new XmlError("expected quoted attribute value");
      pos += 1;
      const end = s.indexOf(quote, pos);
      if (end < 0) throw new XmlError("unterminated attribute value");
      const raw = s.slice(pos, end);
      if (raw.includes("<")) throw new XmlError("unescaped < in attribute value");
      if (Object.prototype.hasOwnProperty.call(attrs, attrName)) throw new XmlError("duplicate attribute " + attrName);
      attrs[attrName] = decodeEntities(raw);
      pos = end + 1;
    }
    const node = { name, attrs, children: [], text: "" };
    for (;;) {
      if (pos >= s.length) throw new XmlError("unterminated element " + name);
      if (s.startsWith("</", pos)) {
        pos += 2;
        const close = parseName();
        skipWs();
        if (close !== name) throw new XmlError("mismatched closing tag: " + close + " for " + name);
        if (s[pos] !== ">") throw new XmlError("expected > in closing tag");
        pos += 1;
        return node;
      }
      if (s.startsWith("<!--", pos)) {
        const end = s.indexOf("-->", pos + 4);
        if (end < 0) throw new XmlError("unterminated comment");
        pos = end + 3;
        continue;
      }
      if (s.startsWith("<?", pos)) {
        const end = s.indexOf("?>", pos + 2);
        if (end < 0) throw new XmlError("unterminated processing instruction");
        pos = end + 2;
        continue;
      }
      if (s[pos] === "<") {
        node.children.push(parseElement());
        continue;
      }
      const next = s.indexOf("<", pos);
      if (next < 0) throw new XmlError("unterminated element content");
      const text = s.slice(pos, next);
      if (text.trim() !== "") {
        if (node.children.length > 0) throw new XmlError("mixed element and text content in " + name);
        node.text += decodeEntities(text);
      }
      pos = next;
    }
  }
  // XML declaration
  if (s.startsWith("<?xml", 0)) {
    const end = s.indexOf("?>");
    if (end < 0) throw new XmlError("unterminated XML declaration");
    pos = end + 2;
  }
  for (;;) {
    skipWs();
    if (pos >= s.length) throw new XmlError("no root element");
    if (s.startsWith("<!--", pos)) {
      const end = s.indexOf("-->", pos + 4);
      if (end < 0) throw new XmlError("unterminated comment");
      pos = end + 3;
      continue;
    }
    break;
  }
  const root = parseElement();
  for (;;) {
    skipWs();
    if (pos >= s.length) break;
    if (s.startsWith("<!--", pos)) {
      const end = s.indexOf("-->", pos + 4);
      if (end < 0) throw new XmlError("unterminated comment");
      pos = end + 3;
      continue;
    }
    throw new XmlError("trailing content after root element");
  }
  return root;
}

function child(node, name) {
  const matches = node.children.filter((c) => c.name === name);
  return matches;
}
function one(node, name, errors, label) {
  const matches = child(node, name);
  if (matches.length !== 1) {
    errors.push((label || name) + " must appear exactly once (found " + matches.length + ")");
    return matches[0] || null;
  }
  return matches[0];
}
function safeRelativePath(p) {
  if (!p || p.startsWith("/") || p.startsWith("\\") || /^[A-Za-z]:/.test(p) || p.includes("..") || p.includes("/")) return false;
  return /^[A-Za-z0-9._-]+(\\[A-Za-z0-9._-]+)*$/.test(p);
}

export function validateManifest(xml, identity) {
  const errors = [];
  if (typeof xml !== "string" || xml.length === 0) return { ok: false, errors: ["empty manifest"] };
  if (xml.length > 64 * 1024) return { ok: false, errors: ["manifest exceeds 64 KiB safety bound"] };
  if (/\{\{[A-Z0-9_]+\}\}/.test(xml)) errors.push("unreplaced template placeholder");
  let root;
  try {
    root = parseXml(xml);
  } catch (err) {
    return { ok: false, errors: ["XML parse error: " + err.message] };
  }
  if (root.name !== "Package") errors.push("root element must be Package");
  const ns = root.attrs.xmlns;
  if (ns !== NS[""]) errors.push("default package namespace mismatch");
  for (const [prefix, uri] of Object.entries(NS)) {
    if (prefix === "") continue;
    if (root.attrs["xmlns:" + prefix] !== uri) errors.push("missing or wrong xmlns:" + prefix);
  }
  if (!root.attrs.IgnorableNamespaces) errors.push("IgnorableNamespaces missing");
  else {
    const tokens = root.attrs.IgnorableNamespaces.split(/\s+/);
    for (const need of ["com", "desktop4", "desktop5"]) if (!tokens.includes(need)) errors.push("IgnorableNamespaces must include " + need);
  }
  // Reject any element outside the audited whitelist, and any extension category
  // other than the two approved ones.
  (function walk(node) {
    if (!ALLOWED_ELEMENTS.has(node.name)) errors.push("unexpected element: " + node.name);
    if (node.name === "uap:Extension" || node.name === "com:Extension" || node.name === "desktop4:Extension") {
      const category = node.attrs.Category;
      if (category !== "windows.comServer" && category !== "windows.fileExplorerContextMenus") errors.push("unapproved extension category: " + String(category));
    }
    for (const c of node.children) walk(c);
  })(root);

  const topAllowed = new Set(["Identity", "Properties", "Resources", "Dependencies", "Capabilities", "Applications"]);
  const topSeen = new Set();
  for (const c of root.children) {
    if (!topAllowed.has(c.name)) errors.push("unexpected Package child: " + c.name);
    if (topSeen.has(c.name)) errors.push("duplicate Package child: " + c.name);
    topSeen.add(c.name);
  }

  const identityEl = one(root, "Identity", errors, "Identity");
  if (identityEl) {
    const name = identityEl.attrs.Name || "";
    if (!IDENTITY_NAME_RE.test(name)) errors.push("Identity/@Name invalid");
    const publisher = identityEl.attrs.Publisher || "";
    if (!publisher || publisher.length > 256) errors.push("Identity/@Publisher invalid");
    for (const ch of publisher) if (ch.codePointAt(0) < 0x20 || ch.codePointAt(0) === 0x7f) errors.push("Identity/@Publisher contains control character");
    if (!/^CN=/.test(publisher)) errors.push("Identity/@Publisher must be a certificate subject starting with CN=");
    const version = identityEl.attrs.Version || "";
    const vm = VERSION_RE.exec(version);
    if (!vm) errors.push("Identity/@Version must be a.b.c.d");
    else for (let i = 1; i <= 4; i += 1) if (Number(vm[i]) > 65535) errors.push("Identity/@Version part exceeds 65535");
    if (identityEl.attrs.ProcessorArchitecture !== "neutral") errors.push("Identity/@ProcessorArchitecture must be neutral");
  }

  const props = one(root, "Properties", errors, "Properties");
  if (props) {
    for (const field of ["DisplayName", "PublisherDisplayName"]) {
      const el = one(props, field, errors, "Properties/" + field);
      if (el) {
        if (!el.text || el.text.length > 256 || el.text.trim() !== el.text) errors.push("Properties/" + field + " invalid");
      }
    }
    const logo = one(props, "Logo", errors, "Properties/Logo");
    if (logo && !safeRelativePath(logo.text)) errors.push("Properties/Logo must be a safe relative path");
    const ext = one(props, "uap10:AllowExternalContent", errors, "Properties/uap10:AllowExternalContent");
    if (ext && ext.text.trim() !== "true") errors.push("Properties/uap10:AllowExternalContent must be true");
  }

  const resources = one(root, "Resources", errors, "Resources");
  if (resources) {
    const langs = child(resources, "Resource");
    if (langs.length === 0) errors.push("Resources must declare at least one language");
    for (const r of langs) if (!r.attrs.Language) errors.push("Resource/@Language missing");
  }

  const deps = one(root, "Dependencies", errors, "Dependencies");
  if (deps) {
    const tdf = one(deps, "TargetDeviceFamily", errors, "TargetDeviceFamily");
    if (tdf) {
      if (tdf.attrs.Name !== "Windows.Desktop") errors.push("TargetDeviceFamily/@Name must be Windows.Desktop");
      if (tdf.attrs.MinVersion !== "10.0.19041.0") errors.push("TargetDeviceFamily/@MinVersion must be 10.0.19041.0");
      if (tdf.attrs.MaxVersionTested !== "10.0.26100.0") errors.push("TargetDeviceFamily/@MaxVersionTested must be 10.0.26100.0");
    }
  }

  const caps = one(root, "Capabilities", errors, "Capabilities");
  if (caps) {
    const names = child(caps, "rescap:Capability").map((c) => c.attrs.Name).sort();
    if (JSON.stringify(names) !== JSON.stringify(["runFullTrust", "unvirtualizedResources"])) {
      errors.push("Capabilities must be exactly rescap runFullTrust and unvirtualizedResources");
    }
  }

  const apps = one(root, "Applications", errors, "Applications");
  let application = null;
  if (apps) {
    const appList = child(apps, "Application");
    if (appList.length !== 1) errors.push("Applications must contain exactly one Application");
    application = appList[0] || null;
  }
  if (application) {
    if (!APPLICATION_ID_RE.test(application.attrs.Id || "")) errors.push("Application/@Id invalid");
    if (application.attrs.Executable !== "MyGoZip.exe") errors.push("Application/@Executable must be MyGoZip.exe");
    if (application.attrs["uap10:TrustLevel"] !== "mediumIL") errors.push("Application must use uap10:TrustLevel=mediumIL");
    if (application.attrs["uap10:RuntimeBehavior"] !== "win32App") errors.push("Application must use uap10:RuntimeBehavior=win32App");
    const visual = one(application, "uap:VisualElements", errors, "Application/uap:VisualElements");
    if (visual) {
      if (visual.attrs.AppListEntry !== "none") errors.push("VisualElements/@AppListEntry must be none");
      for (const attr of ["DisplayName", "Description", "BackgroundColor", "Square150x150Logo", "Square44x44Logo"]) {
        if (!visual.attrs[attr]) errors.push("VisualElements/@" + attr + " missing");
      }
      for (const attr of ["Square150x150Logo", "Square44x44Logo"]) {
        if (visual.attrs[attr] && !safeRelativePath(visual.attrs[attr])) errors.push("VisualElements/@" + attr + " must be a safe relative path");
      }
    }
    const extensions = one(application, "Extensions", errors, "Application/Extensions");
    if (extensions) {
      const comExt = child(extensions, "com:Extension");
      const menuExt = child(extensions, "desktop4:Extension");
      if (extensions.children.length !== 2 || comExt.length !== 1 || menuExt.length !== 1) {
        errors.push("Extensions must contain exactly the com and desktop4 extensions");
      }
      if (comExt[0]) {
        if (comExt[0].attrs.Category !== "windows.comServer") errors.push("com:Extension category mismatch");
        const server = one(comExt[0], "com:ComServer", errors, "com:ComServer");
        if (server) {
          const surrogate = one(server, "com:SurrogateServer", errors, "com:SurrogateServer");
          if (surrogate) {
            const classes = child(surrogate, "com:Class");
            if (classes.length !== 1) errors.push("com:SurrogateServer must register exactly one com:Class");
            for (const cls of classes) {
              if (!identity || cls.attrs.Id !== identity.modernExplorerCommandClsid) errors.push("com:Class/@Id must equal identity modernExplorerCommandClsid");
              if (cls.attrs.Path !== "shell\\MyGoZipShell.dll") errors.push("com:Class/@Path must be shell\\MyGoZipShell.dll");
              if (cls.attrs.ThreadingModel !== "STA") errors.push("com:Class/@ThreadingModel must be STA");
            }
          }
        }
      }
      if (menuExt[0]) {
        if (menuExt[0].attrs.Category !== "windows.fileExplorerContextMenus") errors.push("desktop4:Extension category mismatch");
        const menus = one(menuExt[0], "desktop4:FileExplorerContextMenus", errors, "desktop4:FileExplorerContextMenus");
        if (menus) {
          const types = child(menus, "desktop5:ItemType");
          const seen = new Set();
          for (const t of types) {
            const type = t.attrs.Type;
            if (type !== "*" && type !== "Directory") errors.push("desktop5:ItemType/@Type must be * or Directory (found " + String(type) + ")");
            if (seen.has(type)) errors.push("duplicate ItemType " + String(type));
            seen.add(type);
            const verbs = child(t, "desktop5:Verb");
            if (verbs.length !== 1) errors.push("ItemType " + String(type) + " must have exactly one desktop5:Verb");
            for (const v of verbs) {
              if (v.attrs.Id !== "MyGoZip") errors.push("desktop5:Verb/@Id must be MyGoZip");
              if (!identity || v.attrs.Clsid !== identity.modernExplorerCommandClsid) errors.push("desktop5:Verb/@Clsid must equal identity modernExplorerCommandClsid");
            }
          }
          if (!seen.has("*") || !seen.has("Directory") || seen.size !== 2) errors.push("ItemTypes must be exactly * and Directory");
        }
      }
    }
  }
  if (identity && typeof xml === "string") {
    if (xml.includes(identity.legacyContextMenuClsid)) errors.push("legacy CLSID must not appear in the modern sparse package manifest");
    if (!xml.includes(identity.modernExplorerCommandClsid)) errors.push("modern CLSID missing from manifest");
  }
  if (/fileTypeAssociation|urlSchemes|windows\.fileAssociations/i.test(xml)) errors.push("forbidden association/scheme declaration present");
  return { ok: errors.length === 0, errors };
}

export function loadIdentity(identityPath = defaultIdentity) {
  const identity = JSON.parse(fs.readFileSync(identityPath, "utf8"));
  if (identity.schemaVersion !== 1) throw new Error("identity schemaVersion must be 1");
  return identity;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const manifestPath = process.argv[2];
    if (!manifestPath) throw new Error("usage: validate-appx-manifest.mjs <manifest.xml> [identity.json]");
    const identity = loadIdentity(process.argv[3] || defaultIdentity);
    const xml = fs.readFileSync(manifestPath, "utf8");
    const result = validateManifest(xml, identity);
    if (!result.ok) {
      console.error("FAIL: " + manifestPath);
      for (const err of result.errors) console.error("  - " + err);
      process.exit(1);
    }
    console.log("OK: " + manifestPath + " (static validation only; not packed/signed/registered)");
  } catch (err) {
    console.error("FAIL: " + err.message);
    process.exit(1);
  }
}
