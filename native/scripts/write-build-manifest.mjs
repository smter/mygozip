#!/usr/bin/env node
// Writes engine-build.json for a completed macOS arm64 build. It verifies the
// patch bytes against the embedded source manifest and the prepared-tree
// marker before recording hashes, toolchain and the live capability snapshot.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { execFileSync } from 'node:child_process';

function parseArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i += 2) {
    if (!argv[i].startsWith('--') || i + 1 >= argv.length) {
      throw new Error('bad argument: ' + argv[i]);
    }
    out[argv[i].slice(2)] = argv[i + 1];
  }
  return out;
}

function sha256(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function sha256File(p) {
  return sha256(fs.readFileSync(p));
}

function run(cmd, args) {
  try {
    return execFileSync(cmd, args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
  } catch (err) {
    return null;
  }
}

function countFiles(dir) {
  let count = 0;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === '.git') continue;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) count += countFiles(full);
    else if (entry.isFile()) count += 1;
  }
  return count;
}

function hashTree(dir) {
  const hash = crypto.createHash('sha256');
  function walk(current, rel) {
    const entries = fs.readdirSync(current, { withFileTypes: true })
      .sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
    for (const entry of entries) {
      if (entry.name === '.git') continue;
      const full = path.join(current, entry.name);
      const name = rel ? rel + '/' + entry.name : entry.name;
      if (entry.isDirectory()) walk(full, name);
      else if (entry.isFile()) {
        hash.update(name + '\0');
        hash.update(fs.readFileSync(full));
        hash.update('\0');
      }
    }
  }
  walk(dir, '');
  return hash.digest('hex');
}

function supportSource(srcDir, rel) {
  return { file: rel, sha256: sha256File(path.join(srcDir, rel)) };
}

const args = parseArgs(process.argv.slice(2));
for (const key of ['native', 'work', 'out']) {
  if (!args[key]) throw new Error('missing --' + key);
}
const nativeDir = path.resolve(args.native);
const workDir = path.resolve(args.work);
const outDir = path.resolve(args.out);
const srcDir = path.join(workDir, 'src');
const depsDir = path.join(workDir, 'deps');

const source = JSON.parse(fs.readFileSync(path.join(nativeDir, 'worker', 'manifest_source.json'), 'utf8'));

for (const patch of source.patches) {
  const actual = sha256File(path.join(nativeDir, patch.file));
  if (actual !== patch.sha256) {
    throw new Error('patch hash mismatch for ' + patch.file + ': ' + actual + ' != ' + patch.sha256);
  }
}
const patchConcat = Buffer.concat(source.patches.map((p) => fs.readFileSync(path.join(nativeDir, p.file))));
const patchOverall = sha256(patchConcat);

const marker = {};
for (const line of fs.readFileSync(path.join(srcDir, '.mygozip-prepared'), 'utf8').trim().split('\n')) {
  const eq = line.indexOf('=');
  if (eq > 0) marker[line.slice(0, eq)] = line.slice(eq + 1);
}
if (marker.commit !== source.upstream.commit) {
  throw new Error('prepared source commit ' + marker.commit + ' does not match ' + source.upstream.commit);
}
if (marker.mile !== source.dependency.commit) {
  throw new Error('prepared Mile.Mobility commit ' + marker.mile + ' does not match ' + source.dependency.commit);
}
if (marker.patches !== patchOverall) {
  throw new Error('prepared source patch marker ' + marker.patches + ' does not match patches on disk');
}

const licensesDir = path.join(outDir, 'licenses');
fs.mkdirSync(licensesDir, { recursive: true });
const nanazipLicense = path.join(licensesDir, 'NanaZip-License.md');
const mileLicense = path.join(licensesDir, 'Mile.Mobility-License.md');
const noticeLicense = path.join(licensesDir, 'NOTICE.md');
fs.copyFileSync(path.join(srcDir, 'License.md'), nanazipLicense);
fs.copyFileSync(path.join(depsDir, 'Mile.Mobility', 'License.md'), mileLicense);
fs.copyFileSync(path.join(nativeDir, 'manifest', 'NOTICE.md'), noticeLicense);

const artifacts = {};
for (const rel of [
  'bin/engine-worker',
  'bin/NanaZip.Core.so',
  'bin/NanaZip.ZS.Codecs.so',
  'bin/engine-probe',
  'lib/libNanaZipEngine.a',
]) {
  const full = path.join(outDir, rel);
  const st = fs.statSync(full);
  artifacts[rel] = { sha256: sha256File(full), bytes: st.size };
}

const capabilities = JSON.parse(fs.readFileSync(path.join(workDir, 'capabilities.json'), 'utf8'));

const build = {
  schema: 1,
  builtAt: new Date().toISOString(),
  protocolVersion: source.protocolVersion,
  abiVersion: source.abiVersion,
  platform: { os: process.platform === 'darwin' ? 'darwin' : process.platform, arch: process.arch },
  upstream: {
    repository: source.upstream.repository,
    tag: source.upstream.tag,
    tagObject: source.upstream.tagObject,
    commit: source.upstream.commit,
    version: source.upstream.version,
  },
  source: {
    preparedTreeCommit: marker.commit,
    fileCount: countFiles(srcDir),
    patchOverallSha256: patchOverall,
    mileMobilityCommit: marker.mile,
  },
  patches: source.patches.map((p) => ({ file: p.file, sha256: p.sha256 })),
  toolchain: {
    clang: (run('xcrun', ['clang++', '--version']) || 'unknown').split('\n')[0],
    go: run('go', ['version']) || 'unknown',
    kernel: run('uname', ['-srm']) || 'unknown',
  },
  flags: {
    target: 'darwin-arm64',
    arch: '-arch arm64',
    minMacOS: '11.0',
    optimization: '-O2 -DNDEBUG',
    coreDefines: ['Z7_EXTERNAL_CODECS', 'SIS_SCRIPT', 'ZSTD_MULTITHREAD', 'ZSTD_LEGACY_SUPPORT'],
    zsCodecsDefines: ['ZSTD_LEGACY_SUPPORT', 'ZSTD_MULTITHREAD'],
    link: 'libNanaZipEngine.a linked into Go cgo worker; NanaZip.ZS.Codecs.so and NanaZip.Core.so loaded at runtime',
    notBuilt: ['NanaZip.Codecs', 'NanaZip.Universal console front end'],
  },
  modules: {
    core: {
      artifact: 'bin/NanaZip.Core.so',
      sourceDir: 'NanaZip.Core',
      sourceTreeSha256: hashTree(path.join(srcDir, 'NanaZip.Core')),
      license: 'licenses/NanaZip-License.md',
    },
    zsCodecs: {
      artifact: 'bin/NanaZip.ZS.Codecs.so',
      sourceDir: 'NanaZip.ZS.Codecs',
      sourceTreeSha256: hashTree(path.join(srcDir, 'NanaZip.ZS.Codecs')),
      supportSources: [
        'NanaZip.Core/SevenZip/CPP/Common/MyWindows.cpp',
        'NanaZip.Core/SevenZip/CPP/Common/StringConvert.cpp',
        'NanaZip.Core/SevenZip/CPP/Common/UTFConvert.cpp',
        'NanaZip.Codecs/LZ4/lz4.c',
        'NanaZip.Codecs/LZ4/lz4frame.c',
        'NanaZip.Codecs/LZ4/lz4hc.c',
        'NanaZip.Codecs/xxHash/xxhash.c',
        'NanaZip.Codecs/Zstandard/compress/hist.c',
      ].map((rel) => supportSource(srcDir, rel)),
      license: 'licenses/NanaZip-License.md',
      thirdParty: [
        { component: 'Brotli', license: 'MIT' },
        { component: 'Kanzi', license: 'Apache-2.0' },
        { component: 'Lizard', license: 'BSD-2-Clause' },
        { component: 'LZ5', license: 'BSD-2-Clause' },
        { component: 'LZ4', license: 'BSD-2-Clause' },
        { component: 'xxHash', license: 'BSD-2-Clause' },
        { component: 'Zstandard (hist.c only)', license: 'BSD-3-Clause or GPLv2' },
        { component: '7-Zip (NanaZip.ZS.Codecs/SevenZip)', license: '7-Zip License' },
      ],
    },
  },
  artifacts,
  licenses: {
    nanazip: { path: 'licenses/NanaZip-License.md', sha256: sha256File(nanazipLicense) },
    mileMobility: { path: 'licenses/Mile.Mobility-License.md', sha256: sha256File(mileLicense) },
    notice: { path: 'licenses/NOTICE.md', sha256: sha256File(noticeLicense) },
  },
  capabilities,
  scopeNotes: source.scopeNotes,
};

const outFile = path.join(outDir, 'bin', 'engine-build.json');
fs.writeFileSync(outFile, JSON.stringify(build, null, 2) + '\n');
console.log('wrote ' + outFile);
