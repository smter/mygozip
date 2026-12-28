#!/usr/bin/env node
// Verifies and collects the MyGoZip runtime license bundle.
// Reads native/licenses/manifest.json, checks the versioned texts against the
// pinned source trees, and writes a packageable bundle plus a SHA-256 manifest.
// Engineering tool only; it does not decide legal compliance.

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { execFileSync } from 'node:child_process';

const SCRIPT_PATH = fileURLToPath(import.meta.url);
const SCRIPT_REL = 'native/scripts/collect-license-bundle.mjs';
const ROOT = path.resolve(path.dirname(SCRIPT_PATH), '..', '..');
const MANIFEST_REL = 'native/licenses/manifest.json';
const README_REL = 'native/licenses/README.md';
const BUNDLE_NAME = 'license-bundle.json';
const SCRIPT_SHA = sha256(fs.readFileSync(SCRIPT_PATH));

function sha256(buf) { return crypto.createHash('sha256').update(buf).digest('hex'); }
function sha256Text(s) { return sha256(Buffer.from(s, 'utf8')); }
function readJson(p) { return JSON.parse(fs.readFileSync(p, 'utf8')); }
function normText(s) { return s.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n').replace(/\r/g, '\n'); }
function isSafeRel(p) {
  if (typeof p !== 'string' || p === '' || path.isAbsolute(p)) return false;
  const clean = path.posix.normalize(p);
  return clean === p && !clean.startsWith('../') && clean !== '..';
}

function parseArgs(argv) {
  const out = { _: [] };
  const key = (s) => s.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) { out._.push(a); continue; }
    const eq = a.indexOf('=');
    if (eq > 0) { out[key(a.slice(2, eq))] = a.slice(eq + 1); continue; }
    const k = key(a.slice(2));
    if (i + 1 < argv.length && !argv[i + 1].startsWith('--')) out[k] = argv[++i];
    else out[k] = true;
  }
  return out;
}

function goEnv(name) {
  try { return execFileSync('go', ['env', name], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim(); }
  catch { throw new Error('cannot resolve Go environment (' + name + '); pass --goroot/--gomodcache explicitly or use --skip-sources'); }
}

function resolveRoots(args, skipSources) {
  const abs = (v) => path.resolve(String(v));
  const roots = {
    repo: ROOT,
    nanazip: args.nanazipSrc ? abs(args.nanazipSrc) : path.join(ROOT, 'tmp/native-engine-worker/src'),
    mileDeps: args.mileDeps ? abs(args.mileDeps) : path.join(ROOT, 'tmp/native-engine-worker/deps/Mile.Mobility'),
    goroot: args.goroot ? abs(args.goroot) : null,
    gomodcache: args.gomodcache ? abs(args.gomodcache) : null,
    mileJsonPkg: args.mileJsonPkg ? abs(args.mileJsonPkg) : path.join(ROOT, 'tmp/extra-read-formats-hashers/deps/mile.json.1.0.1057'),
    mileHelpersPkg: args.mileHelpersPkg ? abs(args.mileHelpersPkg) : path.join(ROOT, 'tmp/extra-read-formats-hashers/deps/mile.windows.helpers.1.0.1485'),
    nupkgDir: args.nupkgDir ? abs(args.nupkgDir) : path.join(ROOT, 'tmp/native-extended-codecs/packages'),
  };
  if (!skipSources) {
    if (!roots.goroot) roots.goroot = goEnv('GOROOT');
    if (!roots.gomodcache) roots.gomodcache = goEnv('GOMODCACHE');
  }
  return roots;
}

function sourcePath(roots, rootId, file) {
  if (!isSafeRel(file)) throw new Error('unsafe relative source path: ' + file);
  const base = roots[rootId];
  if (!base) throw new Error('unknown source root: ' + rootId);
  return path.join(base, file);
}
function verifySourceFile(roots, rootId, file, expectedSha, label) {
  const p = sourcePath(roots, rootId, file);
  if (!fs.existsSync(p)) throw new Error('missing source ' + rootId + ':' + file + (label ? ' (' + label + ')' : ''));
  const buf = fs.readFileSync(p);
  const sha = sha256(buf);
  if (expectedSha && sha !== expectedSha) throw new Error('source sha256 mismatch for ' + rootId + ':' + file);
  return { sha256: sha, bytes: buf.length };
}

function leadingBlock(text) {
  const lines = normText(text).split('\n');
  let i = 0;
  while (i < lines.length && lines[i].trim() === '') i++;
  if (i >= lines.length) return '';
  const first = lines[i].trimStart();
  if (first.startsWith('/*')) {
    const out = [];
    for (let j = i; j < lines.length; j++) {
      out.push(lines[j]);
      if (lines[j].includes('*/')) break;
    }
    return out.join('\n').replace(/\s+$/, '');
  }
  if (first.startsWith('//')) {
    const out = [];
    for (let j = i; j < lines.length && lines[j].trimStart().startsWith('//'); j++) out.push(lines[j]);
    return out.join('\n').replace(/\s+$/, '');
  }
  return '';
}

function loadManifest() {
  const m = readJson(path.join(ROOT, MANIFEST_REL));
  if (!m || m.schema !== 1) throw new Error('unsupported manifest schema');
  if (!Array.isArray(m.texts) || !Array.isArray(m.components) || !Array.isArray(m.artifacts)) throw new Error('manifest is missing texts/components/artifacts');
  return m;
}

function validateManifest(m) {
  const compIds = new Set();
  for (const c of m.components) {
    if (!c.id || compIds.has(c.id)) throw new Error('duplicate or empty component id: ' + c.id);
    compIds.add(c.id);
    if (!c.noticesLabel) throw new Error('component ' + c.id + ' has no noticesLabel');
    if (!Array.isArray(c.texts) || c.texts.length === 0) throw new Error('component ' + c.id + ' has no license texts');
    if (!Array.isArray(c.copyright)) throw new Error('component ' + c.id + ' has no copyright list');
    if (c.copyrightSource && !['source-headers', 'license-text'].includes(c.copyrightSource)) throw new Error('component ' + c.id + ' has an invalid copyrightSource');
  }
  const textIds = new Set();
  for (const t of m.texts) {
    if (!t.id || textIds.has(t.id)) throw new Error('duplicate or empty text id: ' + t.id);
    textIds.add(t.id);
    if (!isSafeRel(t.repoPath) || !isSafeRel(t.bundlePath)) throw new Error('text ' + t.id + ' has an unsafe path');
    if (!/^[0-9a-f]{64}$/.test(t.sha256 || '')) throw new Error('text ' + t.id + ' has an invalid sha256');
    if (!Number.isInteger(t.bytes) || t.bytes <= 0) throw new Error('text ' + t.id + ' has invalid bytes');
    if (!Array.isArray(t.components) || t.components.length === 0) throw new Error('text ' + t.id + ' lists no components');
    for (const cid of t.components) if (!compIds.has(cid)) throw new Error('text ' + t.id + ' references unknown component ' + cid);
    if (t.bundlePath !== 'LICENSE' && !t.bundlePath.startsWith('licenses/')) throw new Error('text ' + t.id + ' must live under licenses/ or be LICENSE');
  }
  for (const c of m.components) for (const tid of c.texts) if (!textIds.has(tid)) throw new Error('component ' + c.id + ' references unknown text ' + tid);
  for (const a of m.artifacts) {
    if (!a.path || !Array.isArray(a.components) || a.components.length === 0) throw new Error('artifact entry is incomplete');
    for (const cid of a.components) if (!compIds.has(cid)) throw new Error('artifact ' + a.path + ' references unknown component ' + cid);
  }
  for (const en of m.extractedNotices || []) {
    if (!textIds.has(en.text)) throw new Error('extracted notice references unknown text ' + en.text);
    if (!compIds.has(en.component)) throw new Error('extracted notice references unknown component ' + en.component);
    if (!Array.isArray(en.mustContain) || en.mustContain.length === 0) throw new Error('extracted notice ' + en.text + ' has no mustContain checks');
  }
  return { compIds, textIds };
}

function verifyCheckedIn(m) {
  const { compIds, textIds } = validateManifest(m);
  if (!isSafeRel(README_REL) || !fs.existsSync(path.join(ROOT, README_REL))) throw new Error('missing ' + README_REL);
  if (!fs.existsSync(path.join(ROOT, 'THIRD_PARTY_NOTICES.md'))) throw new Error('missing THIRD_PARTY_NOTICES.md');
  if (!fs.existsSync(path.join(ROOT, 'docs/legal/rebuilding.md'))) throw new Error('missing docs/legal/rebuilding.md');
  if (m.pins?.repo?.licenseSha256 && fs.existsSync(path.join(ROOT, 'LICENSE'))) {
    const sha = sha256(fs.readFileSync(path.join(ROOT, 'LICENSE')));
    if (sha !== m.pins.repo.licenseSha256) throw new Error('root LICENSE sha256 does not match pins.repo.licenseSha256');
  }
  for (const t of m.texts) {
    const p = path.join(ROOT, t.repoPath);
    if (!fs.existsSync(p)) throw new Error('missing checked-in license text: ' + t.repoPath);
    const buf = fs.readFileSync(p);
    if (buf.length !== t.bytes) throw new Error('size mismatch for ' + t.repoPath + ' (manifest ' + t.bytes + ', disk ' + buf.length + ')');
    if (sha256(buf) !== t.sha256) throw new Error('sha256 mismatch for ' + t.repoPath);
  }
  const notices = fs.readFileSync(path.join(ROOT, 'THIRD_PARTY_NOTICES.md'), 'utf8');
  for (const c of m.components) {
    if (!notices.includes(c.noticesLabel)) throw new Error('THIRD_PARTY_NOTICES.md does not mention component label: ' + c.noticesLabel);
  }
  const labels = [...compIds].map((id) => m.components.find((c) => c.id === id).noticesLabel);
  return { texts: m.texts.length, components: m.components.length, labels };
}

function versionEvidenceCheck(name, linesText) {
  const flat = linesText.replace(/[ \t]+/g, ' ');
  const expect = {
    brotli: ['BROTLI_VERSION_MAJOR 1', 'BROTLI_VERSION_MINOR 2', 'BROTLI_VERSION_PATCH 1'],
    zstd: ['ZSTD_VERSION_MAJOR 1', 'ZSTD_VERSION_MINOR 6', 'ZSTD_VERSION_RELEASE 0'],
    blake3: ['BLAKE3_VERSION_STRING "1.8.7"'],
    lizard: ['LIZARD_VERSION_MAJOR 2', 'LIZARD_VERSION_MINOR 2', 'LIZARD_VERSION_RELEASE 0'],
    lz5: ['LZ5_VERSION "v1.5.1"'],
    nlohmannJson: ['NLOHMANN_JSON_VERSION_MAJOR 3', 'NLOHMANN_JSON_VERSION_MINOR 12', 'NLOHMANN_JSON_VERSION_PATCH 0'],
  }[name] || [];
  for (const token of expect) if (!flat.includes(token)) throw new Error('version evidence for ' + name + ' does not contain expected token: ' + token);
}

function verifySources(m, roots) {
  const report = { checked: true, roots: [], optionalNotPresent: [], packages: [] };
  for (const id of ['nanazip', 'mileDeps', 'goroot', 'gomodcache']) {
    if (!roots[id] || !fs.existsSync(roots[id])) throw new Error('required source root "' + id + '" is unavailable; pass the matching option or use --skip-sources');
  }
  const pin = m.pins;
  // NanaZip prepared tree and patches
  {
    const marker = fs.readFileSync(path.join(roots.nanazip, '.mygozip-prepared'), 'utf8');
    if (marker !== pin.nanazip.preparedMarker) throw new Error('prepared NanaZip marker does not match pins.nanazip.preparedMarker');
    verifySourceFile(roots, 'nanazip', pin.nanazip.licensePath, pin.nanazip.licenseSha256, 'NanaZip License.md');
    const concat = [];
    for (const p of pin.nanazip.patches) {
      verifySourceFile(roots, 'repo', p.file, p.sha256, 'patch');
      concat.push(fs.readFileSync(path.join(roots.repo, p.file)));
    }
    if (sha256(Buffer.concat(concat)) !== pin.nanazip.patchOverallSha256) throw new Error('patch overall sha256 mismatch');
  }
  // Mile.Mobility
  {
    const marker = fs.readFileSync(path.join(roots.mileDeps, '.mygozip-prepared'), 'utf8');
    if (marker !== 'commit=' + pin.mileMobility.commit) throw new Error('prepared Mile.Mobility marker does not match the pinned commit');
    verifySourceFile(roots, 'mileDeps', 'License.md', pin.mileMobility.licenseSha256, 'Mile.Mobility License.md');
  }
  // Go toolchain
  {
    const versionFile = path.join(roots.goroot, 'VERSION');
    if (!fs.existsSync(versionFile)) throw new Error('GOROOT VERSION file is missing');
    const ver = fs.readFileSync(versionFile, 'utf8').trim().split('\n')[0].trim();
    if (ver !== pin.go.version) throw new Error('GOROOT VERSION is ' + ver + ', expected ' + pin.go.version);
    verifySourceFile(roots, 'goroot', 'LICENSE', pin.go.licenseSha256, 'Go LICENSE');
    verifySourceFile(roots, 'goroot', 'PATENTS', pin.go.patentsSha256, 'Go PATENTS');
  }
  // Go modules
  for (const mod of pin.goModules || []) {
    const dir = mod.module + '@' + mod.version;
    verifySourceFile(roots, 'gomodcache', dir + '/LICENSE', mod.licenseSha256, mod.module + ' LICENSE');
  }
  // Version evidence files
  for (const [name, p] of Object.entries(pin)) {
    if (!p || !p.evidence) continue;
    const ev = p.evidence;
    verifySourceFile(roots, ev.root, ev.file, ev.sha256, name + ' version evidence');
    const raw = normText(fs.readFileSync(sourcePath(roots, ev.root, ev.file), 'utf8')).split('\n');
    const mrange = /^(\d+)-(\d+)$/.exec(ev.lines || '');
    if (mrange) {
      const a = Number(mrange[1]), b = Number(mrange[2]);
      if (a < 1 || b < a || b > raw.length) throw new Error('version evidence line range is out of bounds for ' + name);
      versionEvidenceCheck(name, raw.slice(a - 1, b).join('\n'));
    }
  }
  // Build evidence and component source files
  const counts = new Map();
  const bump = (rootId) => counts.set(rootId, (counts.get(rootId) || 0) + 1);
  for (const e of m.buildEvidence || []) {
    verifySourceFile(roots, e.root, e.file, e.sha256, 'build evidence');
    bump(e.root);
  }
  for (const c of m.components) {
    for (const sf of c.sourceFiles || []) {
      verifySourceFile(roots, sf.root, sf.file, sf.sha256, c.id);
      bump(sf.root);
    }
  }
  counts.set('goroot', 2);
  counts.set('gomodcache', (pin.goModules || []).length);
  for (const [rootId, n] of [...counts.entries()].sort()) {
    report.roots.push({ id: rootId, filesChecked: n });
  }
  // Extracted / collected notices: blocks and mustContain checks
  const compById = new Map(m.components.map((c) => [c.id, c]));
  for (const en of m.extractedNotices || []) {
    const t = m.texts.find((x) => x.id === en.text);
    const c = compById.get(en.component);
    const notice = normText(fs.readFileSync(path.join(ROOT, t.repoPath), 'utf8'));
    const srcKeys = new Set((c.sourceFiles || []).map((sf) => sf.root + ':' + sf.file));
    for (const hf of en.headerFiles || []) {
      if (!srcKeys.has('nanazip:' + hf)) throw new Error('extracted notice ' + en.text + ' header file is not in component sourceFiles: ' + hf);
      const block = leadingBlock(fs.readFileSync(sourcePath(roots, 'nanazip', hf), 'utf8'));
      if (!block) throw new Error('no leading license block in ' + hf);
      if (!notice.includes(block)) throw new Error('notice ' + en.text + ' does not contain the verbatim header from ' + hf);
    }
    for (const hf of en.repoHeaderFiles || []) {
      if (!srcKeys.has('repo:' + hf)) throw new Error('extracted notice ' + en.text + ' repo header is not in component sourceFiles: ' + hf);
      const block = leadingBlock(fs.readFileSync(sourcePath(roots, 'repo', hf), 'utf8'));
      if (!block) throw new Error('no leading license block in ' + hf);
      if (!notice.includes(block)) throw new Error('notice ' + en.text + ' does not contain the verbatim repo header from ' + hf);
    }
    for (const s of en.mustContain || []) if (!notice.includes(s)) throw new Error('notice ' + en.text + ' is missing required text: ' + s);
    if (en.copyrightSource === 'source-headers') {
      const all = (c.sourceFiles || []).map((sf) => normText(fs.readFileSync(sourcePath(roots, sf.root, sf.file), 'utf8'))).join('\n');
      for (const cp of c.copyright || []) if (!all.includes(cp)) throw new Error('component ' + c.id + ' copyright is not present in its source files: ' + cp);
    }
  }
  // Text origins: verify every pinned/copied license text against its actual source.
  for (const t of m.texts) {
    const o = t.origin || {};
    switch (o.kind) {
      case 'repo-file':
        verifySourceFile(roots, 'repo', o.path, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'pinned-nanazip':
        verifySourceFile(roots, 'nanazip', o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'pinned-file':
        verifySourceFile(roots, o.root, o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'goroot':
        verifySourceFile(roots, 'goroot', o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'module-cache':
        verifySourceFile(roots, 'gomodcache', o.module + '@' + o.version + '/' + o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'nuget-package-copy':
        if (fs.existsSync(roots.mileJsonPkg)) verifySourceFile(roots, 'mileJsonPkg', o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'nuget-package':
        if (fs.existsSync(roots.mileHelpersPkg)) verifySourceFile(roots, 'mileHelpersPkg', o.file, o.sha256 || t.sha256, 'text ' + t.id);
        break;
      case 'upstream-canonical':
      case 'extracted-from-source':
      case 'collected-from-source':
        break;
      default:
        throw new Error('unknown origin kind for text ' + t.id + ': ' + o.kind);
    }
  }
  // Optional NuGet evidence
  const optional = [
    ['mileJsonPkg', path.join(roots.mileJsonPkg, 'License.md'), 'f9386d4176d4d4a609a95d43f057cbfab37725280ce8a6f7572f0c4adc522db1'],
    ['mileJsonPkg', path.join(roots.mileJsonPkg, 'Mile.Json.nuspec'), null],
    ['mileHelpersPkg', path.join(roots.mileHelpersPkg, 'License.md'), 'f9386d4176d4d4a609a95d43f057cbfab37725280ce8a6f7572f0c4adc522db1'],
    ['mileHelpersPkg', path.join(roots.mileHelpersPkg, 'Mile.Windows.Helpers.nuspec'), null],
  ];
  for (const [name, p, sha] of optional) {
    const root = name === 'mileJsonPkg' ? roots.mileJsonPkg : roots.mileHelpersPkg;
    if (!fs.existsSync(root)) { if (!report.optionalNotPresent.includes(name)) report.optionalNotPresent.push(name); continue; }
    if (!fs.existsSync(p)) throw new Error('optional NuGet package root is present but missing ' + path.basename(p));
    if (sha && sha256(fs.readFileSync(p)) !== sha) throw new Error('NuGet package license sha mismatch: ' + path.basename(p));
  }
  if (fs.existsSync(roots.nupkgDir)) {
    for (const [name, sha] of [
      ['mile.json.1.0.1057.nupkg', '65102331b4dd23ac11ad47921fc535f93ee670013b06634e10662e14c3035d44'],
      ['mile.windows.helpers.1.0.1485.nupkg', '6f9cb81a34346ff2d05394c4f67455adac0acd75aaf8d6852a3162a9a7160dd3'],
    ]) {
      const p = path.join(roots.nupkgDir, name);
      if (!fs.existsSync(p)) throw new Error('nupkg dir is present but missing ' + name);
      const buf = fs.readFileSync(p);
      if (sha256(buf) !== sha) throw new Error('nupkg sha256 mismatch for ' + name);
      report.packages.push({ name, sha256: sha, bytes: buf.length });
    }
  } else {
    report.optionalNotPresent.push('nupkgDir');
  }
  return report;
}

function verifyAll(m, roots, skipSources) {
  const checked = verifyCheckedIn(m);
  const sources = skipSources ? { checked: false, roots: [], optionalNotPresent: [], packages: [] } : verifySources(m, roots);
  return { checked, sources };
}

function scanNoUserPaths(label, text) {
  const needles = ['/Users/', '/private/var/', '/var/folders/', 'C:\\Users\\'];
  const home = os.homedir();
  if (home && home.length > 1 && text.includes(home)) throw new Error(label + ' contains the local home path');
  for (const n of needles) if (text.includes(n)) throw new Error(label + ' contains an absolute local path fragment: ' + n);
}

function buildBundle(args, skipSources) {
  if (!args.out || args.out === true) throw new Error('bundle requires --out <dir>');
  const outDir = path.resolve(String(args.out));
  if (outDir === ROOT || ROOT.startsWith(outDir + path.sep)) throw new Error('refusing to write the bundle over the repository or an ancestor');
  if (outDir === path.parse(outDir).root) throw new Error('refusing to write the bundle at the filesystem root');
  const m = loadManifest();
  const roots = resolveRoots(args, skipSources);
  const { checked, sources } = verifyAll(m, roots, skipSources);
  fs.rmSync(outDir, { recursive: true, force: true });
  fs.mkdirSync(path.join(outDir, 'licenses'), { recursive: true });

  const files = [];
  const addFile = (relPath, buf, role) => {
    if (!isSafeRel(relPath)) throw new Error('unsafe output path: ' + relPath);
    const p = path.join(outDir, relPath);
    fs.mkdirSync(path.dirname(p), { recursive: true });
    fs.writeFileSync(p, buf);
    files.push({ path: relPath, role, sha256: sha256(buf), bytes: buf.length });
  };
  const licenseBuf = fs.readFileSync(path.join(ROOT, 'LICENSE'));
  const noticesBuf = fs.readFileSync(path.join(ROOT, 'THIRD_PARTY_NOTICES.md'));
  const sourceInstructionsBuf = fs.readFileSync(path.join(ROOT, 'docs/legal/rebuilding.md'));
  const readmeBuf = fs.readFileSync(path.join(ROOT, README_REL));
  const manifestBuf = fs.readFileSync(path.join(ROOT, MANIFEST_REL));
  addFile('LICENSE', licenseBuf, 'project-license');
  addFile('THIRD_PARTY_NOTICES.md', noticesBuf, 'third-party-notices');
  addFile('SOURCE_INSTRUCTIONS.md', sourceInstructionsBuf, 'source-instructions');
  addFile('licenses/README.md', readmeBuf, 'license-bundle-readme');
  addFile('licenses/manifest.json', manifestBuf, 'license-manifest');
  for (const t of m.texts) {
    const buf = fs.readFileSync(path.join(ROOT, t.repoPath));
    if (sha256(buf) !== t.sha256) throw new Error('text changed during bundle: ' + t.id);
    if (t.bundlePath === 'LICENSE') continue;
    addFile(t.bundlePath, buf, 'license-text');
  }
  files.sort((a, b) => a.path < b.path ? -1 : a.path > b.path ? 1 : 0);

  const bundle = {
    schema: 1,
    name: 'MyGoZip runtime license bundle',
    scope: m.scope,
    note: 'Engineering bundle for packaging and verification; not a legal opinion or a compliance certification. LICENSE covers original MyGoZip code only; third-party and upstream components keep their own licenses.',
    generator: { path: SCRIPT_REL, sha256: SCRIPT_SHA },
    inputs: {
      licenseManifest: { path: MANIFEST_REL, bundlePath: 'licenses/manifest.json', sha256: sha256(manifestBuf) },
      projectLicense: { path: 'LICENSE', bundlePath: 'LICENSE', sha256: sha256(licenseBuf) },
      thirdPartyNotices: { path: 'THIRD_PARTY_NOTICES.md', bundlePath: 'THIRD_PARTY_NOTICES.md', sha256: sha256(noticesBuf) },
      sourceInstructions: { path: 'docs/legal/rebuilding.md', bundlePath: 'SOURCE_INSTRUCTIONS.md', sha256: sha256(sourceInstructionsBuf) },
      licenseBundleReadme: { path: README_REL, bundlePath: 'licenses/README.md', sha256: sha256(readmeBuf) },
    },
    pins: m.pins,
    sourceVerification: sources,
    artifacts: m.artifacts,
    components: m.components.map((c) => ({ id: c.id, name: c.name, noticesLabel: c.noticesLabel, license: c.license, texts: c.texts, copyright: c.copyright })),
    files,
  };
  const bundleText = JSON.stringify(bundle, null, 2) + '\n';
  scanNoUserPaths('license-bundle.json', bundleText);
  for (const f of files) {
    if (f.path === 'licenses/manifest.json') continue;
    scanNoUserPaths(f.path, fs.readFileSync(path.join(outDir, f.path), 'utf8'));
  }
  fs.writeFileSync(path.join(outDir, BUNDLE_NAME), bundleText);
  return { outDir, files: files.length, texts: m.texts.length, components: m.components.length, sourceChecked: sources.checked, inputs: checked };
}

function verifyBundle(args) {
  const dir = args._[1] ? path.resolve(args._[1]) : (args.dir ? path.resolve(String(args.dir)) : null);
  if (!dir) throw new Error('verify-bundle requires a bundle directory');
  const bundlePath = path.join(dir, BUNDLE_NAME);
  if (!fs.existsSync(bundlePath)) throw new Error('missing ' + BUNDLE_NAME + ' in bundle');
  const raw = fs.readFileSync(bundlePath, 'utf8');
  const b = JSON.parse(raw);
  if (b.schema !== 1) throw new Error('unsupported bundle schema');
  if (!b.generator || b.generator.path !== SCRIPT_REL) throw new Error('bundle generator path mismatch');
  if (b.generator.sha256 !== SCRIPT_SHA) throw new Error('bundle was produced by a different collector script revision');
  if (!Array.isArray(b.files) || b.files.length === 0) throw new Error('bundle has no files list');
  const listed = new Set();
  for (const f of b.files) {
    if (!isSafeRel(f.path)) throw new Error('unsafe bundle path: ' + f.path);
    if (listed.has(f.path)) throw new Error('duplicate bundle path: ' + f.path);
    listed.add(f.path);
    const p = path.join(dir, f.path);
    if (!fs.existsSync(p)) throw new Error('bundle file is missing: ' + f.path);
    const buf = fs.readFileSync(p);
    if (buf.length !== f.bytes) throw new Error('bundle file size mismatch: ' + f.path);
    if (sha256(buf) !== f.sha256) throw new Error('bundle file sha256 mismatch: ' + f.path);
  }
  // Manifest and root files must match the current repository sources.
  const curManifest = sha256(fs.readFileSync(path.join(ROOT, MANIFEST_REL)));
  if (b.inputs?.licenseManifest?.sha256 !== curManifest) throw new Error('bundle license manifest does not match ' + MANIFEST_REL);
  for (const [key, rel, bundleRel] of [
    ['projectLicense', 'LICENSE', 'LICENSE'],
    ['thirdPartyNotices', 'THIRD_PARTY_NOTICES.md', 'THIRD_PARTY_NOTICES.md'],
    ['sourceInstructions', 'docs/legal/rebuilding.md', 'SOURCE_INSTRUCTIONS.md'],
  ]) {
    const cur = sha256(fs.readFileSync(path.join(ROOT, rel)));
    if (b.inputs[key].sha256 !== cur) throw new Error('bundle input ' + key + ' does not match ' + rel);
    const got = sha256(fs.readFileSync(path.join(dir, bundleRel)));
    if (got !== cur) throw new Error('bundle file ' + bundleRel + ' does not match ' + rel);
  }
  const extras = [];
  const walk = (rel) => {
    const abs = path.join(dir, rel);
    for (const e of fs.readdirSync(abs, { withFileTypes: true })) {
      const sub = rel ? rel + '/' + e.name : e.name;
      if (e.isDirectory()) walk(sub);
      else if (e.isFile() && !listed.has(sub) && sub !== BUNDLE_NAME) extras.push(sub);
    }
  };
  walk('');
  scanNoUserPaths(BUNDLE_NAME, raw);
  return { dir, files: b.files.length, extras: extras.sort(), generator: b.generator.sha256.slice(0, 16) };
}

function cmdCheck(args) {
  const skipSources = !!args.skipSources;
  const m = loadManifest();
  const roots = resolveRoots(args, skipSources);
  const { checked, sources } = verifyAll(m, roots, skipSources);
  return { texts: checked.texts, components: checked.components, sourceChecked: sources.checked, roots: sources.roots, optionalNotPresent: sources.optionalNotPresent, packages: sources.packages };
}

function cmdSelftest() {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'mygozip-license-selftest-'));
  const report = { cases: 0 };
  const mustFail = (label, fn) => {
    report.cases++;
    let failed = false;
    try { fn(); } catch { failed = true; }
    if (!failed) throw new Error('selftest expected failure: ' + label);
  };
  try {
    const out = path.join(tmp, 'bundle');
    buildBundle({ out }, true);
    report.cases++;
    const ok = verifyBundle({ _: ['verify-bundle', out] });
    if (ok.files !== ok.files) throw new Error('unreachable');
    // Tampered text must fail verification.
    const target = path.join(out, 'licenses', 'LZ4-NOTICE.txt');
    const saved = fs.readFileSync(target);
    fs.appendFileSync(target, 'tamper\n');
    mustFail('tampered license text', () => verifyBundle({ _: ['verify-bundle', out] }));
    fs.writeFileSync(target, saved);
    // Removed text must fail verification.
    fs.rmSync(target);
    mustFail('missing license text', () => verifyBundle({ _: ['verify-bundle', out] }));
    fs.writeFileSync(target, saved);
    // Changed manifest hash must fail verification.
    const bp = path.join(out, BUNDLE_NAME);
    const b = JSON.parse(fs.readFileSync(bp, 'utf8'));
    const f = b.files.find((x) => x.path === 'licenses/LZ4-NOTICE.txt');
    const originalSha = f.sha256;
    f.sha256 = '0'.repeat(64);
    fs.writeFileSync(bp, JSON.stringify(b, null, 2) + '\n');
    mustFail('tampered bundle manifest hash', () => verifyBundle({ _: ['verify-bundle', out] }));
    f.sha256 = originalSha;
    fs.writeFileSync(bp, JSON.stringify(b, null, 2) + '\n');
    // Wrong source root must fail source verification.
    const empty = path.join(tmp, 'empty-nanazip');
    fs.mkdirSync(empty);
    mustFail('wrong nanazip source root', () => cmdCheck({ nanazipSrc: empty }));
    report.cases++;
    cmdCheck({ skipSources: true });
    report.bundleOk = true;
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
  return report;
}

function main() {
  const argv = process.argv.slice(2);
  const args = parseArgs(argv);
  const cmd = args._[0];
  if (!cmd || cmd === 'help' || args.help) {
    console.log('usage:');
    console.log('  node native/scripts/collect-license-bundle.mjs check [options]');
    console.log('  node native/scripts/collect-license-bundle.mjs bundle --out <dir> [options]');
    console.log('  node native/scripts/collect-license-bundle.mjs verify-bundle <dir>');
    console.log('  node native/scripts/collect-license-bundle.mjs selftest');
    console.log('options: --skip-sources --nanazip-src <dir> --mile-deps <dir> --goroot <dir> --gomodcache <dir>');
    console.log('         --mile-json-pkg <dir> --mile-helpers-pkg <dir> --nupkg-dir <dir>');
    return;
  }
  if (cmd === 'check') {
    const r = cmdCheck(args);
    console.log('license check ok: texts=' + r.texts + ' components=' + r.components + ' sourceChecked=' + r.sourceChecked);
    for (const root of r.roots) console.log('  verified ' + root.id + ': ' + root.filesChecked + ' files');
    if (r.optionalNotPresent.length) console.log('  optional package evidence not present: ' + r.optionalNotPresent.join(', '));
    for (const p of r.packages) console.log('  verified nupkg ' + p.name + ' ' + p.sha256.slice(0, 16) + ' (' + p.bytes + ' bytes)');
    return;
  }
  if (cmd === 'bundle') {
    const skipSources = !!args.skipSources;
    const r = buildBundle(args, skipSources);
    console.log('license bundle ok: files=' + r.files + ' texts=' + r.texts + ' components=' + r.components + ' sourceChecked=' + r.sourceChecked);
    const b = readJson(path.join(r.outDir, BUNDLE_NAME));
    console.log('license-bundle.json sha256=' + sha256(fs.readFileSync(path.join(r.outDir, BUNDLE_NAME))) + ' bytes=' + fs.statSync(path.join(r.outDir, BUNDLE_NAME)).size);
    console.log('bundle=' + (r.outDir.startsWith(ROOT + path.sep) ? path.relative(ROOT, r.outDir) : r.outDir));
    return;
  }
  if (cmd === 'verify-bundle') {
    const r = verifyBundle(args);
    console.log('bundle verify ok: files=' + r.files + ' generator=' + r.generator + (r.extras.length ? ' extras=' + r.extras.join(',') : ''));
    return;
  }
  if (cmd === 'selftest') {
    const r = cmdSelftest();
    console.log('collector selftest ok: cases=' + r.cases + ' bundleOk=' + r.bundleOk);
    return;
  }
  throw new Error('unknown command: ' + cmd);
}

try {
  main();
} catch (err) {
  console.error('error: ' + (err && err.message ? err.message : String(err)));
  process.exit(1);
}
