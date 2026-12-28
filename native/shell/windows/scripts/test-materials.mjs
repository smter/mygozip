#!/usr/bin/env node
// Deterministic tests for the sparse MSIX manifest template/generator/validator
// and the installer hook static checks. No MakeAppx/SignTool/certificate is
// used; this proves template/validator behaviour only, not a packed/signed
// package or real Explorer registration.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { generateManifest, loadIdentity } from "./generate-appx-manifest.mjs";
import { validateManifest } from "./validate-appx-manifest.mjs";
import { analyzeInstallerNsh } from "./check-installer-nsh.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, "../../../..");
const outDir = process.argv[2] || path.join(root, "tmp/windows-native-shell/materials");
fs.mkdirSync(outDir, { recursive: true });

let checks = 0;
const failures = [];
function check(cond, name) {
  checks += 1;
  if (!cond) failures.push(name);
}
function expectInvalid(xml, identity, name) {
  const r = validateManifest(xml, identity);
  check(!r.ok, name);
}
function expectThrow(fn, name) {
  let threw = false;
  try {
    fn();
  } catch (err) {
    threw = true;
  }
  check(threw, name);
}

const identity = loadIdentity();
const baseParams = {
  identityName: "MyGoZipShellTest",
  publisher: "CN=MyGoZip Test",
  version: "0.1.0.0",
  applicationId: "MyGoZip",
  displayName: "MyGoZip",
  publisherDisplayName: "MyGoZip Test",
};

const manifest = generateManifest(baseParams, identity);
fs.writeFileSync(path.join(outDir, "AppxManifest.sample.xml"), manifest);
const positive = validateManifest(manifest, identity);
check(positive.ok, "generated sample manifest validates: " + positive.errors.join("; "));
check(manifest.includes(identity.modernExplorerCommandClsid), "modern CLSID present");
check(!manifest.includes(identity.legacyContextMenuClsid), "legacy CLSID absent");
check(!manifest.includes("{{"), "no template placeholder remains");
check(manifest.includes('Path="shell\\MyGoZipShell.dll"'), "fixed DLL path");
check(manifest.includes('ThreadingModel="STA"'), "STA threading model");
check(manifest.includes('<desktop5:ItemType Type="*">') && manifest.includes('<desktop5:ItemType Type="Directory">'), "file and folder item types");
check(!manifest.includes('Type="Directory\\Background"'), "no folder background item type");
check(!manifest.includes("fileTypeAssociation") && !manifest.includes("urlSchemes"), "no association/scheme declarations");
check(manifest.includes("AppListEntry=\"none\""), "AppListEntry none");
check(manifest.includes("uap10:AllowExternalContent>true<"), "external content allowed");

// identity consistency with the generated table and JSON wrapper
const header = fs.readFileSync(path.join(root, "native/shell/generated/shell_menu_win.h"), "utf8");
check(header.includes('kModernExplorerCommandClsid[] = "' + identity.modernExplorerCommandClsid + '";'), "generated header modern CLSID matches identity");
const wrapper = JSON.parse(fs.readFileSync(path.join(root, "native/shell/generated/shell-menu.json"), "utf8"));
check(wrapper.payload.windowsIdentity.modernExplorerCommandClsid === identity.modernExplorerCommandClsid, "generated JSON modern CLSID matches identity");
check(wrapper.payload.windowsIdentity.legacyContextMenuClsid === identity.legacyContextMenuClsid, "generated JSON legacy CLSID matches identity");
check(header.includes('kManifestVersion[] = "' + wrapper.manifestVersion + '"'), "generated manifestVersion consistent");

// generator parameter bounds and escaping
expectThrow(() => generateManifest({ ...baseParams, identityName: "ab" }, identity), "short identity name rejected");
expectThrow(() => generateManifest({ ...baseParams, identityName: "../MyGoZip" }, identity), "unsafe identity name rejected");
expectThrow(() => generateManifest({ ...baseParams, version: "1.2.3" }, identity), "three-part version rejected");
expectThrow(() => generateManifest({ ...baseParams, version: "1.2.3.70000" }, identity), "version part >65535 rejected");
expectThrow(() => generateManifest({ ...baseParams, applicationId: "a b" }, identity), "application id with space rejected");
expectThrow(() => generateManifest({ ...baseParams, publisher: "CN=bad\nname" }, identity), "control character publisher rejected");
expectThrow(() => generateManifest({ ...baseParams, publisher: "" }, identity), "empty publisher rejected");
expectThrow(() => generateManifest({ ...baseParams, displayName: "x".repeat(257) }, identity), "oversize display name rejected");
const escaped = generateManifest({ ...baseParams, displayName: "MyGo & <Zip>" }, identity);
check(escaped.includes("MyGo &amp; &lt;Zip&gt;"), "display name XML-escaped");
const escapedResult = validateManifest(escaped, identity);
check(escapedResult.ok, "escaped manifest validates: " + escapedResult.errors.join("; "));
check(!escaped.includes("<Zip>"), "raw markup never injected");

// negative manifest mutations
expectInvalid(manifest.replaceAll(identity.modernExplorerCommandClsid, "00000000-0000-4000-8000-000000000000"), identity, "wrong CLSID rejected");
expectInvalid(manifest.replaceAll(identity.modernExplorerCommandClsid, identity.legacyContextMenuClsid), identity, "legacy CLSID in modern manifest rejected");
expectInvalid(manifest.replace('Path="shell\\MyGoZipShell.dll"', 'Path="shell\\..\\MyGoZipShell.dll"'), identity, "DLL path traversal rejected");
expectInvalid(manifest.replace('Path="shell\\MyGoZipShell.dll"', 'Path="C:\\tmp\\MyGoZipShell.dll"'), identity, "absolute DLL path rejected");
expectInvalid(manifest.replace('Executable="MyGoZip.exe"', 'Executable="other.exe"'), identity, "non-fixed executable rejected");
expectInvalid(manifest.replace('Executable="MyGoZip.exe"', 'Executable="..\\MyGoZip.exe"'), identity, "path in executable rejected");
expectInvalid(manifest.replace('AppListEntry="none" ', ''), identity, "AppListEntry none required");
expectInvalid(manifest.replace('ProcessorArchitecture="neutral"', 'ProcessorArchitecture="x64"'), identity, "neutral architecture required");
expectInvalid(manifest.replace('<rescap:Capability Name="unvirtualizedResources" />', ''), identity, "unvirtualizedResources required");
expectInvalid(manifest.replace('<Resource Language="zh-cn" />', '').replace('<Resource Language="en-us" />', ''), identity, "at least one Resource language required");
expectInvalid(manifest.replace('Publisher="CN=MyGoZip Test"', 'Publisher="MyGoZip Test"'), identity, "publisher must be certificate subject CN=...");
expectInvalid(manifest.replace('</desktop4:FileExplorerContextMenus>', '  <desktop5:ItemType Type="Directory\\Background"><desktop5:Verb Id="MyGoZip" Clsid="' + identity.modernExplorerCommandClsid + '" /></desktop5:ItemType>\n          </desktop4:FileExplorerContextMenus>'), identity, "background item type rejected");
expectInvalid(manifest.replace('</Extensions>', '  <uap:Extension Category="windows.fileTypeAssociation"><uap:FileTypeAssociation Name="x" /></uap:Extension>\n      </Extensions>'), identity, "extra file type association extension rejected");
expectInvalid(manifest.replace('</Extensions>', '  <uap:Extension Category="windows.protocol"><uap:Protocol Name="mygozip" /></uap:Extension>\n      </Extensions>'), identity, "url/protocol scheme extension rejected");
expectInvalid(manifest.replace('<DisplayName>MyGoZip</DisplayName>', '<DisplayName>{{LEFTOVER}}</DisplayName>'), identity, "leftover template placeholder rejected");
expectInvalid(manifest.replace('Publisher="CN=MyGoZip Test"', 'Publisher="CN=A&B"'), identity, "unescaped ampersand rejected");
expectInvalid(manifest.replace('<uap:VisualElements', '<uap:Extension Category="windows.fileTypeAssociation" /><uap:VisualElements'), identity, "unexpected nested extension rejected");
expectInvalid(manifest.replace('<TargetDeviceFamily Name="Windows.Desktop" MinVersion="10.0.19041.0" MaxVersionTested="10.0.26100.0" />', '<TargetDeviceFamily Name="Windows.Desktop" MinVersion="10.0.10240.0" MaxVersionTested="10.0.26100.0" />'), identity, "unsupported MinVersion rejected");
expectInvalid(manifest.replace(/<com:Class[^>]*\/>/, '<com:Class Id="' + identity.modernExplorerCommandClsid + '" Path="shell\\MyGoZipShell.dll" ThreadingModel="MTA" />'), identity, "non-STA threading model rejected");
expectInvalid(manifest.replace('<desktop5:ItemType Type="Directory">', '<desktop5:ItemType Type="Drive">').replace('Type="*">', 'Type="*">'), identity, "unexpected ItemType Drive rejected");
expectInvalid(manifest + 'trailing', identity, "trailing content rejected");
expectInvalid(manifest.replace('</Package>', '<Unknown /></Package>'), identity, "unknown top-level element rejected");
expectInvalid(manifest.replace('<Resource Language="zh-cn" />', '<Resource />'), identity, "Resource without language rejected");
expectInvalid(manifest, { ...identity, modernExplorerCommandClsid: "00000000-0000-4000-8000-000000000000" }, "identity mismatch rejected");

// Template itself must not validate as-is (placeholders remain).
const template = fs.readFileSync(path.join(here, "..", "AppxManifest.xml.in"), "utf8");
expectInvalid(template, identity, "unrendered template rejected");

// ---- installer.nsh token-aware static checks (NSIS absent: not compiled) ----
const installerPath = path.join(here, "..", "installer.nsh");
const installerText = fs.readFileSync(installerPath, "utf8");
const installerBase = analyzeInstallerNsh(installerText);
check(installerBase.ok, "installer.nsh token analysis accepts the current file: " + installerBase.errors.join("; "));
function mutateInstaller(pattern, replacement, name) {
  const out = installerText.replace(pattern, replacement);
  check(out !== installerText, name + " mutation actually changes code");
  return out;
}
function expectInstallerRejected(mutated, name) {
  const r = analyzeInstallerNsh(mutated);
  check(!r.ok, name);
}
function expectInstallerAccepted(mutated, name) {
  const r = analyzeInstallerNsh(mutated);
  check(r.ok, name + ": " + r.errors.join("; "));
}
// Removing real /SD IDOK while keeping the header comment pseudo token must fail.
const removeSd = mutateInstaller(/^(\s*MessageBox[^\n]*?)\s+\/SD IDOK\s*$/m, "$1", "remove real /SD IDOK");
check(removeSd.includes("/SD IDOK"), "removed-/SD mutant still has a comment pseudo token");
expectInstallerRejected(removeSd, "installer: removing actual /SD IDOK (comments still contain /SD IDOK) is rejected");
// A quoted pseudo token cannot satisfy /SD IDOK.
const quotedSd = mutateInstaller(/^(\s*MessageBox[^\n]*?)\s+\/SD IDOK\s*$/m, '$1 "/SD IDOK"', "quote pseudo /SD IDOK");
check(quotedSd.includes('"/SD IDOK"'), "quoted-/SD mutant has a quoted pseudo token");
expectInstallerRejected(quotedSd, "installer: quoted /SD IDOK text cannot satisfy the real flags");
// Removing the real nsExec line but leaving comment/quoted pseudo text must fail.
const nsExecPattern = /^\s*nsExec::ExecToStack[^\n]*$/m;
expectInstallerRejected(mutateInstaller(nsExecPattern, "  ; nsExec::ExecToStack (comment pseudo only)", "comment nsExec"), "installer: comment-only nsExec::ExecToStack is rejected");
expectInstallerRejected(mutateInstaller(nsExecPattern, '  DetailPrint "nsExec::ExecToStack"', "quoted nsExec"), "installer: quoted nsExec::ExecToStack text is rejected");
expectInstallerRejected(mutateInstaller(nsExecPattern, "  ; nsExec::ExecToStack", "remove nsExec"), "installer: missing actual nsExec::ExecToStack is rejected");
// Exit check and label are required real code.
expectInstallerRejected(mutateInstaller(/^\s*StrCmp[^\n]*$/m, '  ; StrCmp $0 "0" mygozip_integration_cleanup_ok', "comment StrCmp"), "installer: comment-only StrCmp is rejected");
expectInstallerRejected(mutateInstaller(/^\s*mygozip_integration_cleanup_ok:\s*$/m, '  ; mygozip_integration_cleanup_ok:', "comment label"), "installer: comment-only target label is rejected");
expectInstallerRejected(mutateInstaller(/^\s*MessageBox[^\n]*$/m, "  ; MessageBox MB_OK /SD IDOK", "comment MessageBox"), "installer: comment-only MessageBox is rejected");
// Fixed command must stay fixed.
expectInstallerRejected(mutateInstaller(/-{2}mygozip-uninstall-integration/g, "--different-mode", "change cleanup arg"), "installer: altered cleanup command argument is rejected");
// New actual code: registry deletion, shell execution, second macro.
expectInstallerRejected(mutateInstaller("  mygozip_integration_cleanup_ok:", '  DeleteRegKey HKCU "Software\\\\MyGoZip"\n  mygozip_integration_cleanup_ok:', "add DeleteRegKey"), "installer: actual DeleteRegKey is rejected");
expectInstallerRejected(mutateInstaller("  mygozip_integration_cleanup_ok:", "  ExecWait '\"cmd.exe\" /c echo hi'\n  mygozip_integration_cleanup_ok:", "add ExecWait cmd"), "installer: actual ExecWait/cmd.exe is rejected");
expectInstallerRejected(mutateInstaller(/^!endif[^\n]*$/m, '!macro customInstall\n  DetailPrint "x"\n!macroend\n!endif ; MYGOZIP_INSTALLER_NSH', "add second macro"), "installer: second macro is rejected");
expectInstallerRejected(mutateInstaller("  mygozip_integration_cleanup_ok:", "  /SD IDOK\n  mygozip_integration_cleanup_ok:", "bare SD tokens"), "installer: /SD IDOK outside MessageBox is rejected");
// Comments and quoted text with pseudo/forbidden tokens are inert while real
// code stays intact (comments never satisfy required code either).
const pseudoComments = mutateInstaller("  mygozip_integration_cleanup_ok:", '  ; DeleteRegKey HKCU "Software\\\\MyGoZip" /SD IDOK\n  ; ExecWait "cmd.exe"\n  DetailPrint "/SD IDOK (quoted pseudo)"\n  mygozip_integration_cleanup_ok:', "add comment/quoted pseudo");
expectInstallerAccepted(pseudoComments, "installer: comment and quoted pseudo tokens are inert when real code is present");
check(!analyzeInstallerNsh("; /SD IDOK within a comment\n/* ExecWait cmd.exe */\n; nsExec::ExecToStack").ok, "installer: a script made only of comments is rejected");

const result = { checks, failures, ok: failures.length === 0, outDir, identity, manifestVersion: wrapper.manifestVersion };
fs.writeFileSync(path.join(outDir, "materials-evidence.json"), JSON.stringify(result, null, 2) + "\n");
if (failures.length > 0) {
  console.error("FAIL: " + failures.length + " of " + checks + " material checks failed");
  for (const f of failures) console.error("  - " + f);
  process.exit(1);
}
console.log("PASS: " + checks + " material checks; sample=" + path.join(outDir, "AppxManifest.sample.xml"));
