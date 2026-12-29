#!/usr/bin/env node
// Verifies a developer MyGoZip package: app bundle, engine manifest, nested
// ad-hoc signatures, license bundle, corresponding-source archive, app zip,
// optional outer developer package and receipt. Engineering checks only; not a
// legal opinion or compliance certification.

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { spawnSync } from 'node:child_process';

const USAGE = 'usage: node native/scripts/verify-native-package.mjs --app <MyGoZip.app> --source <source.tar.gz> --receipt <build-receipt.json> [--package <developer-package.zip>] [--json-out <file>] | --tree-hash <dir>';

function parseArgs(argv) {
  const out = { _: [] };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) { out._.push(a); continue; }
    const eq = a.indexOf('=');
    if (eq > 0) { out[a.slice(2, eq)] = a.slice(eq + 1); continue; }
    const k = a.slice(2);
    if (i + 1 < argv.length && !argv[i + 1].startsWith('--')) out[k] = argv[++i];
    else out[k] = true;
  }
  return out;
}

function sha256(buf) { return crypto.createHash('sha256').update(buf).digest('hex'); }
function sha256File(p) { return sha256(fs.readFileSync(p)); }
function readJson(p) { return JSON.parse(fs.readFileSync(p, 'utf8')); }
function run(cmd, args, opts) {
  const r = spawnSync(cmd, args, Object.assign({ encoding: 'utf8', maxBuffer: 256 * 1024 * 1024 }, opts || {}));
  if (r.error) return { status: -1, stdout: '', stderr: String(r.error.message), out: String(r.error.message) };
  return { status: r.status == null ? -1 : r.status, stdout: r.stdout || '', stderr: r.stderr || '', out: (r.stdout || '') + (r.stderr || '') };
}
function walkFiles(dir, rel) {
  const out = [];
  const here = rel ? path.join(dir, rel) : dir;
  for (const e of fs.readdirSync(here, { withFileTypes: true }).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0)) {
    const sub = rel ? rel + '/' + e.name : e.name;
    if (e.isDirectory()) out.push(...walkFiles(dir, sub));
    else if (e.isFile()) out.push(sub);
  }
  return out;
}
function hashTree(dir) {
  const hash = crypto.createHash('sha256');
  const walk = (current, rel) => {
    const entries = fs.readdirSync(current, { withFileTypes: true }).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
    for (const e of entries) {
      if (e.name === '.git') continue;
      const full = path.join(current, e.name);
      const name = rel ? rel + '/' + e.name : e.name;
      if (e.isDirectory()) walk(full, name);
      else if (e.isFile()) { hash.update(name + '\0'); hash.update(fs.readFileSync(full)); hash.update('\0'); }
    }
  };
  walk(dir, '');
  return hash.digest('hex');
}
function stable(v) {
  if (Array.isArray(v)) return '[' + v.map(stable).join(',') + ']';
  if (v && typeof v === 'object') return '{' + Object.keys(v).sort().map((k) => JSON.stringify(k) + ':' + stable(v[k])).join(',') + '}';
  return JSON.stringify(v);
}

const LOCAL_PATTERNS = [
  { name: 'home-dir', re: /\/Users\/[A-Za-z0-9._-]+\// },
  { name: 'private-tmp', re: /\/private\/tmp\// },
  { name: 'var-folders', re: /\/var\/folders\// },
  { name: 'windows-user', re: /C:\\\\Users\\\\[A-Za-z0-9._-]+/ },
  { name: 'linux-home', re: /\/home\/[A-Za-z0-9._-]+\// },
  { name: 'build-workspace', re: /native-artifact-packaging/ },
];
function scanText(label, text, findings, opts) {
  for (const p of LOCAL_PATTERNS) {
    if (opts && opts.skip && opts.skip.includes(p.name)) continue;
    if (p.re.test(text)) findings.push({ file: label, pattern: p.name });
  }
}
function isTextBuffer(buf) {
  const n = Math.min(buf.length, 4096);
  for (let i = 0; i < n; i++) if (buf[i] === 0) return false;
  return true;
}
function parseInfoPlist(p) {
  const r = run('plutil', ['-convert', 'json', '-o', '-', p]);
  if (r.status !== 0) return null;
  try { return JSON.parse(r.stdout); } catch { return null; }
}
function parseBuildInfo(bin) {
  const r = run('go', ['version', '-m', bin]);
  const text = r.out;
  const pick = (re) => { const m = re.exec(text); return m ? m[1].trim() : null; };
  return {
    status: r.status,
    raw: text,
    go: pick(/^.+?: (go\d+\.\d+\.\d+)/),
    path: pick(/^\s+path\s+(\S+)/m),
    vcs: pick(/^\s+build\s+vcs=(\S+)/m),
    vcsRevision: pick(/^\s+build\s+vcs\.revision=(\S+)/m),
    vcsModified: pick(/^\s+build\s+vcs\.modified=(\S+)/m),
    vcsTime: pick(/^\s+build\s+vcs\.time=(\S+)/m),
    trimpath: /^\s+build\s+-trimpath=true/m.test(text),
    tags: pick(/^\s+build\s+-tags=(\S+)/m),
  };
}
function codesignInfo(p) {
  const r = run('codesign', ['-dv', '--verbose=4', p]);
  const text = r.out;
  return {
    status: r.status, raw: text,
    identifier: (/^Identifier=(.+)$/m.exec(text) || [])[1] || null,
    signature: (/^Signature=(.+)$/m.exec(text) || [])[1] || null,
    team: (/^TeamIdentifier=(.+)$/m.exec(text) || [])[1] || null,
    flags: (/ flags=(0x[0-9a-f]+\([^)]*\))/.exec(text) || [])[1] || null,
    authority: /^Authority=/m.test(text),
  };
}
function binaryHas(buf, needle) { return buf.includes(Buffer.from(needle, 'utf8')); }

const args = parseArgs(process.argv.slice(2));
if (args['tree-hash']) {
  console.log(hashTree(path.resolve(String(args['tree-hash']))));
  process.exit(0);
}
if (!args.app || !args.source || !args.receipt) { console.error(USAGE); process.exit(2); }

const APP = path.resolve(String(args.app));
const SOURCE = path.resolve(String(args.source));
const RECEIPT_PATH = path.resolve(String(args.receipt));
const RELEASE_DIR = path.dirname(APP);
const errors = [];
const checks = [];
function check(id, ok, detail) {
  checks.push({ id, ok: !!ok, detail: detail ? String(detail) : '' });
  if (!ok) errors.push(id + (detail ? ': ' + detail : ''));
  if (!ok) console.error('FAIL ' + id + (detail ? ': ' + detail : ''));
  else console.log('ok   ' + id + (detail ? ': ' + detail : ''));
}
function section(name) { console.log('--- ' + name + ' ---'); }

let tmp = null;
function cleanup() { if (tmp) { try { fs.rmSync(tmp, { recursive: true, force: true }); } catch {} } }

try {
  if (!fs.existsSync(APP) || !fs.statSync(APP).isDirectory()) throw new Error('missing app bundle: ' + APP);
  if (!fs.existsSync(SOURCE)) throw new Error('missing source archive: ' + SOURCE);
  if (!fs.existsSync(RECEIPT_PATH)) throw new Error('missing receipt: ' + RECEIPT_PATH);
  tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'mygozip-package-verify-'));
  const receipt = readJson(RECEIPT_PATH);
  const appName = path.basename(APP);
  const resources = path.join(APP, 'Contents', 'Resources');
  const binDir = path.join(resources, 'bin');

  section('receipt and app identity');
  check('receipt.schema', receipt.schema === 1 && receipt.kind === 'mygozip-developer-package-receipt', 'schema=' + receipt.schema + ' kind=' + receipt.kind);
  check('receipt.product', receipt.product && receipt.product.name === 'MyGoZip' && receipt.product.identifier === 'com.mygozip.app' && receipt.product.platform === 'darwin-arm64');
  check('receipt.signing.developer-only', receipt.signing && receipt.signing.formal === false && receipt.signing.notarized === false && receipt.signing.identity === '-' && receipt.signing.gatekeeperDisabled === false);
  const plist = parseInfoPlist(path.join(APP, 'Contents', 'Info.plist'));
  check('app.info-plist', !!plist, 'parsed Info.plist');
  if (plist) {
    check('app.identifier', plist.CFBundleIdentifier === 'com.mygozip.app', String(plist.CFBundleIdentifier));
    check('app.version', String(plist.CFBundleShortVersionString || '') === String(receipt.product.version), String(plist.CFBundleShortVersionString));
    check('app.executable', plist.CFBundleExecutable === 'MyGoZip', String(plist.CFBundleExecutable));
  }

  section('engine manifest and live capabilities');
  const manifestPath = path.join(binDir, 'engine-build.json');
  check('manifest.exists', fs.existsSync(manifestPath), 'Contents/Resources/bin/engine-build.json');
  const manifest = readJson(manifestPath);
  check('manifest.sha256', sha256File(manifestPath) === receipt.engine.manifestSha256, sha256File(manifestPath));
  check('manifest.platform', manifest.platform && manifest.platform.os === 'darwin' && manifest.platform.arch === 'arm64', JSON.stringify(manifest.platform));
  check('manifest.upstream', manifest.upstream && manifest.upstream.tag === '7.0.1935.0' && manifest.upstream.commit === 'b41904d1c7d5ea8401af91b107f8f6c9411d3df5' && manifest.upstream.tagObject === '5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b');
  check('manifest.mile-mobility', manifest.source && manifest.source.mileMobilityCommit === 'e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce');
  const caps = manifest.capabilities;
  check('caps.counts', caps && caps.formats.length === 82 && caps.codecs.length === 36 && caps.hashers.length === 47, caps ? [caps.formats.length, caps.codecs.length, caps.hashers.length].join('/') : 'missing');
  const fmtNames = new Set((caps.formats || []).map((f) => f.name));
  for (const n of ['7z', 'zip', 'tar']) check('caps.format.' + n, fmtNames.has(n), n);
  for (const n of ['Windows Overlay Filter', 'Windows Storage Spaces', 'Windows Side-by-Side (SxS)']) check('caps.absent.' + n, !fmtNames.has(n), n);
  const registration = manifest.modules.codecs.registration;
  check('registration', registration.formatsFinalTarget === 18 && registration.formatsEnabled === 15 && registration.formatsNotYet.length === 3 && registration.hashersEnabled === 30);
  const worker = path.join(binDir, 'engine-worker');
  const live = run(worker, ['--dump-capabilities', '--module-dir', binDir], { cwd: binDir, env: { PATH: process.env.PATH || '/usr/bin:/bin' } });
  check('worker.live-caps-exit', live.status === 0, 'exit=' + live.status + ' ' + live.stderr.slice(0, 200));
  let liveCaps = null;
  try { liveCaps = JSON.parse(live.stdout); } catch {}
  check('worker.live-caps-equal-manifest', !!liveCaps && stable(liveCaps) === stable(caps));

  section('artifacts, roles and signed bytes');
  const artKeys = Object.keys(manifest.artifacts || {}).sort();
  const receiptArts = (receipt.engine && receipt.engine.artifacts) || [];
  const roleByPath = new Map(receiptArts.map((a) => [a.path, a.role]));
  check('artifacts.roles', artKeys.length === receiptArts.length && artKeys.every((k) => typeof roleByPath.get(k) === 'string' && roleByPath.get(k).length > 0), artKeys.join(', '));
  let artifactBytesOk = true;
  for (const k of artKeys) {
    const p = path.join(resources, k);
    const meta = manifest.artifacts[k];
    const ok = fs.existsSync(p) && fs.statSync(p).isFile() && sha256File(p) === meta.sha256 && fs.statSync(p).size === meta.bytes;
    if (!ok) { artifactBytesOk = false; check('artifact.' + k, false, 'missing or hash/size mismatch'); }
    const r = receiptArts.find((a) => a.path === k);
    if (r) check('artifact.receipt.' + k, r.sha256 === meta.sha256 && r.bytes === meta.bytes, r.role || '');
  }
  check('artifacts.all-files-match', artifactBytesOk);
  const mm = manifest.multiModuleArtifacts || {};
  const expectedMulti = sha256(Buffer.from(JSON.stringify(mm), 'utf8'));
  check('manifest.multiModuleHash', manifest.multiModuleHash === expectedMulti && receipt.engine.multiModuleHash === expectedMulti, expectedMulti);
  for (const mod of ['core', 'zsCodecs', 'codecs']) {
    const m = manifest.modules[mod];
    check('module.' + mod + '.hash', m && mm[mod] && mm[mod].artifactSha256 === manifest.artifacts[m.artifact].sha256 && mm[mod].sourceTreeSha256 === m.sourceTreeSha256, m && m.artifact);
  }
  check('artifacts.roles-required', ['bin/engine-worker', 'bin/NanaZip.Core.so', 'bin/NanaZip.ZS.Codecs.so', 'bin/NanaZip.Codecs.so', 'bin/engine-probe', 'lib/libNanaZipEngine.a'].every((k) => artKeys.includes(k)));

  section('signatures (ad-hoc developer)');
  const appVerify = run('codesign', ['--verify', '--deep', '--strict', '--verbose=2', APP]);
  check('codesign.app.verify-deep-strict', appVerify.status === 0, 'exit=' + appVerify.status + ' ' + appVerify.out.trim().split('\n').slice(-2).join(' | '));
  const appInfo = codesignInfo(APP);
  check('codesign.app.identifier', appInfo.identifier === 'com.mygozip.app', String(appInfo.identifier));
  check('codesign.app.adhoc', appInfo.signature === 'adhoc' && appInfo.team === 'not set' && /adhoc/.test(appInfo.flags || '') && !appInfo.authority, String(appInfo.flags));
  const nested = ['bin/engine-worker', 'bin/NanaZip.Core.so', 'bin/NanaZip.ZS.Codecs.so', 'bin/NanaZip.Codecs.so', 'bin/engine-probe'];
  for (const rel of nested) {
    const p = path.join(resources, rel);
    const v = run('codesign', ['--verify', '--strict', p]);
    const info = codesignInfo(p);
    check('codesign.nested.' + rel, v.status === 0 && info.signature === 'adhoc', 'exit=' + v.status + ' sig=' + info.signature);
  }
  const spctl = run('spctl', ['-a', '-vv', APP]);
  check('gatekeeper.spctl-expected-reject', receipt.signing.formal === false ? spctl.status !== 0 : true, 'exit=' + spctl.status + ' ' + spctl.out.trim().split('\n').slice(-1)[0]);
  const stapler = run('xcrun', ['stapler', 'validate', APP]);
  check('notarization.no-ticket-expected', receipt.signing.notarized === false ? stapler.status !== 0 : true, 'exit=' + stapler.status);
  const xattr = run('xattr', ['-l', APP]);
  check('quarantine.not-present-on-built-app', !/com\.apple\.quarantine/.test(xattr.out), 'xattr exit=' + xattr.status);

  section('build stamps and local-path hygiene');
  const appBin = path.join(APP, 'Contents', 'MacOS', 'MyGoZip');
  const appStamp = parseBuildInfo(appBin);
  check('stamp.app.vcs-revision', appStamp.vcsRevision === receipt.release.sha, String(appStamp.vcsRevision));
  check('stamp.app.vcs-not-dirty', appStamp.vcsModified === 'false', String(appStamp.vcsModified));
  check('stamp.app.trimpath', appStamp.trimpath === true, 'trimpath=' + appStamp.trimpath);
  check('stamp.app.path', appStamp.path === 'mygozip', String(appStamp.path));
  const workerStamp = parseBuildInfo(worker);
  check('stamp.worker.vcs-revision', workerStamp.vcsRevision === receipt.release.sha, String(workerStamp.vcsRevision));
  check('stamp.worker.vcs-not-dirty', workerStamp.vcsModified === 'false', String(workerStamp.vcsModified));
  check('stamp.worker.trimpath', workerStamp.trimpath === true, 'trimpath=' + workerStamp.trimpath);
  for (const rel of ['Contents/MacOS/MyGoZip', 'Contents/Resources/bin/engine-worker', 'Contents/Resources/bin/NanaZip.Core.so', 'Contents/Resources/bin/NanaZip.ZS.Codecs.so', 'Contents/Resources/bin/NanaZip.Codecs.so', 'Contents/Resources/bin/engine-probe']) {
    const buf = fs.readFileSync(path.join(APP, rel));
    const bad = [];
    for (const needle of ['/Users/', '/private/tmp/', 'native-artifact-packaging']) if (binaryHas(buf, needle)) bad.push(needle);
    check('binary-paths.' + rel, bad.length === 0, bad.join(','));
  }
  const coreId = run('otool', ['-D', path.join(binDir, 'NanaZip.Core.so')]).out.trim().split('\n').slice(1).join('\n');
  check('macho.core-install-name', !coreId.includes('/Users/') && !coreId.includes('/private/tmp/'), coreId || 'empty');
  check('go-version-matches', (appStamp.go || '').includes('go1.27.3') && (workerStamp.go || '').includes('go1.27.3'), appStamp.go + ' / ' + workerStamp.go);

  section('source archive');
  const sourceInfo = receipt.source || {};
  const srcSha = sha256File(SOURCE);
  check('source.sha256', srcSha === sourceInfo.sha256 && fs.statSync(SOURCE).size === sourceInfo.bytes, srcSha.slice(0, 16));
  const srcDir = path.join(tmp, 'source');
  fs.mkdirSync(srcDir, { recursive: true });
  const extract = run('tar', ['-xzf', SOURCE, '-C', srcDir]);
  check('source.extract', extract.status === 0, 'exit=' + extract.status + ' ' + extract.stderr.slice(0, 200));
  const srcEntries = fs.readdirSync(srcDir).sort();
  for (const need of ['SHA256SUMS', 'SOURCE-MANIFEST.json', 'REBUILD.md', 'deps', 'mygozip', 'nanazip-prepared']) check('source.entry.' + need, srcEntries.includes(need), need);
  const srcManifestPath = path.join(srcDir, 'SOURCE-MANIFEST.json');
  const srcManifest = readJson(srcManifestPath);
  check('source.manifest.sha256', sha256File(srcManifestPath) === sourceInfo.sourceManifestSha256, sha256File(srcManifestPath).slice(0, 16));
  check('source.manifest.schema', srcManifest.schema === 1 && srcManifest.kind === 'mygozip-corresponding-source-manifest');
  check('source.manifest.release-sha', srcManifest.release && srcManifest.release.sha === receipt.release.sha);
  const projectDir = path.join(srcDir, 'mygozip');
  const projectTree = hashTree(projectDir);
  check('source.project-tree-sha256', projectTree === sourceInfo.projectTreeSha256 && projectTree === srcManifest.project.treeSha256, projectTree.slice(0, 16));
  const excluded = srcManifest.project.excludedFiles || [];
  for (const ex of excluded) check('source.excluded-absent.' + ex.path, !fs.existsSync(path.join(projectDir, ex.path)), 'excluded: ' + (ex.reason || ''));
  check('source.excluded-recorded', excluded.length === (sourceInfo.excludedFiles || []).length);
  const preparedDir = path.join(srcDir, 'nanazip-prepared');
  const preparedTree = hashTree(preparedDir);
  check('source.prepared-tree-sha256', preparedTree === sourceInfo.preparedNanaZipTreeSha256 && preparedTree === srcManifest.nanazip.preparedTreeSha256, preparedTree.slice(0, 16));
  const marker = fs.readFileSync(path.join(preparedDir, '.mygozip-prepared'), 'utf8').trim();
  const expectedMarker = 'commit=' + manifest.upstream.commit + '\nmile=' + srcManifest.mileMobility.commit + '\npatches=' + manifest.source.patchOverallSha256;
  check('source.prepared-marker', marker === expectedMarker, marker.split('\n').join('; '));
  const patches = manifest.patches || [];
  const concat = [];
  let patchOk = true;
  for (const p of patches) {
    const f = path.join(projectDir, 'native', p.file);
    if (!fs.existsSync(f) || sha256File(f) !== p.sha256) { patchOk = false; check('source.patch.' + p.file, false); }
    else concat.push(fs.readFileSync(f));
  }
  check('source.patches', patchOk && patches.length === 2 && sha256(Buffer.concat(concat)) === manifest.source.patchOverallSha256, patches.map((p) => p.file).join(', '));
  check('source.project-has-root-files', ['Makefile', 'AGENTS.md', 'main.go', 'go.mod', 'go.sum', 'native/Makefile', 'native/scripts/build-macos.sh', 'native/scripts/write-build-manifest.mjs', 'native/scripts/collect-license-bundle.mjs', 'docs/legal/rebuilding.md', 'docs/legal/BOM.tsv', 'LICENSE', 'THIRD_PARTY_NOTICES.md', 'native/licenses/manifest.json', 'native/patches/0001-restore-upstream-7zip-posix-files.patch', 'native/patches/0002-port-nanazip-modifications-to-posix.patch', 'native/shim/K7Base.cpp', 'native/engine/NanaZipEngine.cpp', 'native/engine/NanaZipEngine.h'].every((f) => fs.existsSync(path.join(projectDir, f))));
  check('source.project-has-codecs-port', ['README.md', 'scripts/build-codecs-port.sh', 'overlay/NanaZip.Codecs.cpp', 'overlay/NanaZip.Codecs.patch', 'overlay/patches/Ufs.patch', 'overlay/patches/Romfs.patch', 'overlay/patches/WebAssembly.patch', 'overlay/patches/ElectronAsar.patch', 'overlay/patches/Zfs.patch', 'overlay/patches/Pri.patch', 'third_party/mile-json/Mile.Json.h'].every((f) => fs.existsSync(path.join(projectDir, 'native/codecs-port', f))));
  const mileRoot = path.join(srcDir, 'deps', 'Mile.Mobility');
  const mileTree = hashTree(mileRoot);
  check('source.mile-tree-sha256', mileTree === sourceInfo.mileMobilityTreeSha256 && mileTree === srcManifest.mileMobility.treeSha256, mileTree.slice(0, 16));
  check('source.mile-marker', fs.readFileSync(path.join(mileRoot, '.mygozip-prepared'), 'utf8').trim() === 'commit=' + srcManifest.mileMobility.commit);
  check('source.mile-license', sha256File(path.join(mileRoot, 'License.md')) === manifest.licenses.mileMobility.sha256 && sha256File(path.join(mileRoot, 'License.md')) === manifest.licenses.mileMobility.sha256);
  check('source.nanazip-license', sha256File(path.join(preparedDir, 'License.md')) === manifest.licenses.nanazip.sha256);
  for (const mod of ['core', 'zsCodecs', 'codecs']) {
    const m = manifest.modules[mod];
    check('source.tree.' + mod, hashTree(path.join(preparedDir, m.sourceDir)) === m.sourceTreeSha256, m.sourceDir);
  }
  const roots = {
    prepared: preparedDir,
    codecsPort: path.join(projectDir, 'native', 'codecs-port'),
    mobility: path.join(mileRoot, 'Mile.Mobility'),
    json: path.join(projectDir, 'native', 'codecs-port', 'third_party', 'mile-json'),
    native: path.join(projectDir, 'native'),
  };
  let refsOk = true;
  const checkRefs = (label, items) => {
    for (const it of items || []) {
      const base = roots[it.root];
      if (!base) { refsOk = false; check('source.refs.' + label + '.' + it.file, false, 'unknown root ' + it.root); continue; }
      const f = path.join(base, it.file);
      if (!fs.existsSync(f) || sha256File(f) !== it.sha256) { refsOk = false; check('source.refs.' + label + '.' + it.file, false, 'hash mismatch'); }
    }
  };
  const codecs = manifest.modules.codecs;
  checkRefs('codecs-support', codecs.supportSources);
  checkRefs('codecs-port', codecs.portSources);
  checkRefs('codecs-overlay', (codecs.overlayPatches || []).map((p) => ({ root: 'codecsPort', file: p.file, sha256: p.sha256 })));
  checkRefs('codecs-tests', codecs.testScripts);
  checkRefs('zs-support', (manifest.modules.zsCodecs.supportSources || []).map((s) => Object.assign({ root: 'prepared' }, s)));
  check('source.refs.all', refsOk);
  const k7p = path.join(roots.codecsPort, codecs.k7BaseHash.source);
  check('source.k7base', fs.existsSync(k7p) && sha256File(k7p) === codecs.k7BaseHash.sha256, codecs.k7BaseHash.source);
  if (manifest.modules.zsCodecs.lizardFseHuf) {
    let lzOk = true;
    for (const f of manifest.modules.zsCodecs.lizardFseHuf.files) {
      const p = path.join(preparedDir, f.file);
      if (!fs.existsSync(p) || sha256File(p) !== f.sha256) { lzOk = false; check('source.lizard.' + f.file, false); }
    }
    check('source.lizard-fse-huf', lzOk && manifest.modules.zsCodecs.lizardFseHuf.files.length === 5);
  }
  const nuget = sourceInfo.nuget || [];
  let nugetOk = nuget.length >= 2;
  for (const n of nuget) {
    const d = path.join(srcDir, 'deps', 'nuget', n.name);
    if (!fs.existsSync(d) || hashTree(d) !== n.treeSha256) { nugetOk = false; check('source.nuget.' + n.name, false, 'tree hash'); }
    if (n.nupkg) {
      const nf = path.join(srcDir, 'deps', 'nuget', 'packages', n.nupkg);
      if (!fs.existsSync(nf) || sha256File(nf) !== n.nupkgSha256) { nugetOk = false; check('source.nupkg.' + n.nupkg, false); }
    }
  }
  check('source.nuget', nugetOk, nuget.map((n) => n.name).join(', '));
  check('source.has-rebuild-docs', fs.readFileSync(path.join(srcDir, 'REBUILD.md'), 'utf8').includes('build-macos.sh') && fs.readFileSync(path.join(srcDir, 'REBUILD.md'), 'utf8').includes('go mod download') && fs.readFileSync(path.join(srcDir, 'REBUILD.md'), 'utf8').includes('codesign'));
  check('source.has-packaging-scripts', fs.existsSync(path.join(srcDir, 'packaging', 'package-native.sh')) && fs.existsSync(path.join(srcDir, 'packaging', 'verify-native-package.mjs')));
  // SHA256SUMS covers every extracted file.
  const sums = new Map();
  let sumsMalformed = 0;
  for (const line of fs.readFileSync(path.join(srcDir, 'SHA256SUMS'), 'utf8').split('\n')) {
    if (!line.trim()) continue;
    const m = /^([0-9a-f]{64})  (.+)$/.exec(line);
    if (!m) { sumsMalformed++; continue; }
    sums.set(m[2], m[1]);
  }
  const allFiles = walkFiles(srcDir, '').filter((f) => f !== 'SHA256SUMS');
  let sumsOk = sumsMalformed === 0 && allFiles.length === sums.size;
  if (!sumsOk) check('source.sha256sums-count', false, 'files=' + allFiles.length + ' listed=' + sums.size + ' malformed=' + sumsMalformed);
  for (const rel of allFiles) {
    const want = sums.get(rel);
    if (!want || sha256File(path.join(srcDir, rel)) !== want) { sumsOk = false; if (sumsOk) break; }
  }
  check('source.sha256sums', sumsOk, allFiles.length + ' files');
  // No VCS metadata, caches, credentials or builder-local paths in the source archive.
  const badNames = [];
  const badPaths = [];
  for (const rel of walkFiles(srcDir, '')) {
    const parts = rel.split('/');
    if (parts.includes('.git') || parts.includes('node_modules') || parts.some((p) => p === '.DS_Store' || p === '.gitconfig' || p === '.netrc' || p === 'id_rsa' || p.endsWith('.p12'))) { badNames.push(rel); continue; }
    const full = path.join(srcDir, rel);
    if (fs.statSync(full).size > 32 * 1024 * 1024) continue;
    const buf = fs.readFileSync(full);
    if (!isTextBuffer(buf)) continue;
    const skip = [];
    if (rel.endsWith('native/scripts/collect-license-bundle.mjs')) skip.push('var-folders');
    if (rel.endsWith('verify-native-package.mjs')) skip.push('private-tmp', 'build-workspace', 'var-folders');
    if (rel.endsWith('package-native.sh')) skip.push('private-tmp');
    // Test fixtures use placeholder users (alice, x) and native/README.md links
    // to a .scratch issue directory; neutralize only those literals before the
    // generic scan so any other local path in these files is still reported.
    const bs2 = String.fromCharCode(92, 92);
    const winAlice = 'C:' + bs2 + 'Users' + bs2 + 'alice';
    const winX = 'C:' + bs2 + 'Users' + bs2 + 'x';
    let scanBody = buf.toString('utf8');
    if (rel.endsWith('internal/integration/behavior_test.go')) scanBody = scanBody.split(winAlice).join('FIXTURE_WIN_USER');
    if (rel.endsWith('internal/shellbridge/shellbridge_test.go')) scanBody = scanBody.split(winAlice).join('FIXTURE_WIN_USER').split('/' + 'Users' + '/alice/').join('FIXTURE_HOME/').split('/' + 'Users' + '/a/').join('FIXTURE_HOME/');
    if (rel.endsWith('native/shell/windows/tests/test_main.cpp')) scanBody = scanBody.split(winX).join('FIXTURE_WIN_USER');
    if (rel.endsWith('native/README.md')) scanBody = scanBody.split('native-artifact-packaging').join('task-dir');
    const found = [];
    scanText(rel, scanBody, found, { skip });
    for (const f of found) badPaths.push(f.file + ' [' + f.pattern + ']');
  }
  check('source.no-vcs-or-cache-dirs', badNames.length === 0, badNames.slice(0, 5).join(', '));
  check('source.no-local-paths', badPaths.length === 0, badPaths.slice(0, 5).join(', '));

  section('licenses and notices');
  const bundlePath = path.join(resources, 'license-bundle.json');
  const bundle = readJson(bundlePath);
  check('licenses.bundle-json', bundle.schema === 1 && bundle.name === 'MyGoZip runtime license bundle', 'schema=' + bundle.schema);
  for (const rel of ['LICENSE', 'THIRD_PARTY_NOTICES.md', 'SOURCE_INSTRUCTIONS.md', 'license-bundle.json', 'licenses/manifest.json', 'licenses/README.md', 'licenses/NOTICE.md']) {
    check('licenses.file.' + rel, fs.existsSync(path.join(resources, rel)), rel);
  }
  const noticePath = path.join(resources, 'licenses', 'NOTICE.md');
  const noticeSha = sha256File(noticePath);
  check('licenses.notice.hash', noticeSha === manifest.licenses.notice.sha256 && noticeSha === receipt.licenses.notice.sha256, noticeSha.slice(0, 16));
  check('licenses.notice.source-match', noticeSha === sha256File(path.join(projectDir, 'native', 'manifest', 'NOTICE.md')), 'from source archive');
  check('licenses.nanazip.hash', sha256File(path.join(resources, 'licenses', 'NanaZip-License.md')) === manifest.licenses.nanazip.sha256 && sha256File(path.join(resources, 'licenses', 'NanaZip-License.md')) === sha256File(path.join(preparedDir, 'License.md')));
  check('licenses.mile.hash', sha256File(path.join(resources, 'licenses', 'Mile.Mobility-License.md')) === manifest.licenses.mileMobility.sha256 && sha256File(path.join(resources, 'licenses', 'Mile.Mobility-License.md')) === sha256File(path.join(mileRoot, 'License.md')));
  check('licenses.source-instructions-match', sha256File(path.join(resources, 'SOURCE_INSTRUCTIONS.md')) === sha256File(path.join(projectDir, 'docs', 'legal', 'rebuilding.md')));
  check('licenses.license-match', sha256File(path.join(resources, 'LICENSE')) === sha256File(path.join(projectDir, 'LICENSE')));
  check('licenses.third-party-match', sha256File(path.join(resources, 'THIRD_PARTY_NOTICES.md')) === sha256File(path.join(projectDir, 'THIRD_PARTY_NOTICES.md')));
  check('licenses.bundle-receipt', bundle.inputs.projectLicense.sha256 === sha256File(path.join(resources, 'LICENSE')) && bundle.inputs.thirdPartyNotices.sha256 === sha256File(path.join(resources, 'THIRD_PARTY_NOTICES.md')) && bundle.inputs.sourceInstructions.sha256 === sha256File(path.join(resources, 'SOURCE_INSTRUCTIONS.md')));
  const bundleVerify = run('node', [path.join(projectDir, 'native', 'scripts', 'collect-license-bundle.mjs'), 'verify-bundle', resources], { cwd: projectDir });
  check('licenses.bundle-verify', bundleVerify.status === 0 && /bundle verify ok: files=37/.test(bundleVerify.stdout) && /extras=.*licenses\/NOTICE\.md/.test(bundleVerify.stdout), bundleVerify.stdout.trim() || bundleVerify.stderr.trim());
  const bundleFiles = Array.isArray(bundle.files) ? bundle.files.length : 0;
  check('licenses.bundle-file-list', bundleFiles === 37, 'files=' + bundleFiles);

  section('app zip and outer package');
  const appZip = path.join(RELEASE_DIR, receipt.build.app.zip);
  check('zip.exists', fs.existsSync(appZip), receipt.build.app.zip);
  check('zip.sha256', fs.existsSync(appZip) && sha256File(appZip) === receipt.build.app.zipSha256);
  if (fs.existsSync(appZip)) {
    const zipDir = path.join(tmp, 'zip');
    fs.mkdirSync(zipDir, { recursive: true });
    const zx = run('ditto', ['-x', '-k', appZip, zipDir]);
    check('zip.extract', zx.status === 0, 'exit=' + zx.status);
    const zApp = path.join(zipDir, appName);
    check('zip.app-tree-sha256', fs.existsSync(zApp) && hashTree(zApp) === receipt.build.app.treeSha256 && hashTree(zApp) === hashTree(APP), fs.existsSync(zApp) ? hashTree(zApp).slice(0, 16) : 'missing');
    if (fs.existsSync(zApp)) {
      const zv = run('codesign', ['--verify', '--deep', '--strict', '--verbose=2', zApp]);
      check('zip.codesign-verify', zv.status === 0, 'exit=' + zv.status);
    }
  }
  if (args.package) {
    const pkg = path.resolve(String(args.package));
    check('package.exists', fs.existsSync(pkg), path.basename(pkg));
    if (fs.existsSync(pkg)) {
      const pkgDir = path.join(tmp, 'package');
      fs.mkdirSync(pkgDir, { recursive: true });
      const px = run('ditto', ['-x', '-k', pkg, pkgDir]);
      check('package.extract', px.status === 0, 'exit=' + px.status);
      const top = fs.readdirSync(pkgDir).filter((n) => !n.startsWith('.'));
      check('package.top-level', top.length === 1, top.join(', '));
      const inner = path.join(pkgDir, top[0]);
      for (const need of [appName, path.basename(SOURCE), 'build-receipt.json', 'README.md', 'SHA256SUMS']) check('package.contains.' + need, fs.existsSync(path.join(inner, need)), need);
      const ia = path.join(inner, appName);
      if (fs.existsSync(ia)) {
        check('package.app-tree-sha256', hashTree(ia) === receipt.build.app.treeSha256, hashTree(ia).slice(0, 16));
        const iv = run('codesign', ['--verify', '--deep', '--strict', '--verbose=2', ia]);
        check('package.app-codesign', iv.status === 0, 'exit=' + iv.status);
      }
      check('package.source-sha256', fs.existsSync(path.join(inner, path.basename(SOURCE))) && sha256File(path.join(inner, path.basename(SOURCE))) === receipt.source.sha256);
      check('package.receipt-sha256', fs.existsSync(path.join(inner, 'build-receipt.json')) && sha256File(path.join(inner, 'build-receipt.json')) === sha256File(RECEIPT_PATH));
      check('package.readme-sha256', fs.existsSync(path.join(inner, 'README.md')) && sha256File(path.join(inner, 'README.md')) === sha256File(path.join(RELEASE_DIR, 'README.md')));
    }
  }
  const sumsFile = path.join(RELEASE_DIR, 'SHA256SUMS');
  check('release.sha256sums-exists', fs.existsSync(sumsFile), 'SHA256SUMS');
  if (fs.existsSync(sumsFile)) {
    const listed = new Map();
    for (const line of fs.readFileSync(sumsFile, 'utf8').split('\n')) {
      if (!line.trim()) continue;
      const m = /^([0-9a-f]{64})  (.+)$/.exec(line);
      if (m) listed.set(m[2], m[1]);
    }
    let ok = true;
    for (const [rel, want] of listed) {
      const f = path.join(RELEASE_DIR, rel);
      if (!fs.existsSync(f) || sha256File(f) !== want) { ok = false; check('release.sha256sums.' + rel, false); }
    }
    for (const need of [receipt.build.app.zip, path.basename(SOURCE), 'build-receipt.json', 'README.md']) {
      if (!listed.has(need)) { ok = false; check('release.sha256sums-lists.' + need, false); }
    }
    check('release.sha256sums', ok, listed.size + ' entries');
  }

  section('README / receipt claims');
  const readmePath = path.join(RELEASE_DIR, 'README.md');
  check('readme.exists', fs.existsSync(readmePath));
  if (fs.existsSync(readmePath)) {
    const readme = fs.readFileSync(readmePath, 'utf8').toLowerCase();
    for (const [id, needle] of [['developer-only', 'developer'], ['adhoc', 'ad-hoc'], ['not-notarized', 'not notarized'], ['source-offer', 'corresponding source'], ['licenses', 'license'], ['no-legal-cert', 'not a legal']]) check('readme.' + id, readme.includes(needle));
  }
  check('receipt.limits-recorded', receipt.scope && Array.isArray(receipt.scope.notDone) && receipt.scope.notDone.length >= 4);
  // Generated text must not leak builder paths.
  const generatedFindings = [];
  const generatedFiles = [readmePath, RECEIPT_PATH, manifestPath, bundlePath, path.join(resources, 'LICENSE'), path.join(resources, 'THIRD_PARTY_NOTICES.md'), path.join(resources, 'SOURCE_INSTRUCTIONS.md'), path.join(resources, 'licenses', 'README.md'), path.join(resources, 'licenses', 'manifest.json'), path.join(resources, 'licenses', 'NOTICE.md'), srcManifestPath, path.join(srcDir, 'REBUILD.md')];
  for (const f of generatedFiles) {
    if (!fs.existsSync(f)) continue;
    const skip = f.endsWith('verify-native-package.mjs') ? ['build-workspace'] : [];
    scanText(path.relative(RELEASE_DIR, f), fs.readFileSync(f, 'utf8'), generatedFindings, { skip });
    if (path.extname(f) === '.json') {
      const txt = fs.readFileSync(f, 'utf8');
      if (/"\/Users\/[A-Za-z0-9._-]+\//.test(txt)) generatedFindings.push({ file: path.basename(f), pattern: 'home-dir' });
    }
  }
  check('generated.no-local-paths', generatedFindings.length === 0, generatedFindings.slice(0, 5).map((f) => f.file + ' [' + f.pattern + ']').join(', '));

  const report = {
    ok: errors.length === 0,
    generatedAt: new Date().toISOString(),
    app: appName,
    releaseSha: receipt.release.sha,
    manifestSha256: receipt.engine.manifestSha256,
    multiModuleHash: manifest.multiModuleHash,
    capabilities: { formats: caps.formats.length, codecs: caps.codecs.length, hashers: caps.hashers.length },
    sourceSha256: srcSha,
    checks: checks.length,
    errors,
  };
  if (args['json-out']) fs.writeFileSync(path.resolve(String(args['json-out'])), JSON.stringify(report, null, 2) + '\n');
  console.log('package verify ' + (report.ok ? 'PASS' : 'FAIL') + ': checks=' + checks.length + ' failures=' + errors.length);
  cleanup();
  process.exit(report.ok ? 0 : 1);
} catch (err) {
  cleanup();
  console.error('verify-native-package: ' + (err && err.stack ? err.stack : String(err)));
  process.exit(2);
}
