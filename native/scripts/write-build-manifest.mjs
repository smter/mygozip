#!/usr/bin/env node
// Writes engine-build.json for a completed macOS arm64 build. It verifies the
// prepared-tree manifest and patch bytes plus the portable Codecs source and
// overlay hashes, then records the live capability snapshot, the production
// 15/18 registration matrix and (when supplied) the independent hasher/format
// verification reports. The production manifest must see 82 formats, 36 codecs
// and 47 hashers; WOF, Storage Spaces and SxS must not be advertised.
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

function walkFiles(base, rel) {
  const out = [];
  const dir = rel ? path.join(base, rel) : base;
  const entries = fs.readdirSync(dir, { withFileTypes: true })
    .sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0);
  for (const entry of entries) {
    if (entry.name === '.git' || entry.name === '__pycache__' || entry.name.endsWith('.pyc')) continue;
    const sub = rel ? rel + '/' + entry.name : entry.name;
    if (entry.isDirectory()) out.push(...walkFiles(base, sub));
    else if (entry.isFile()) out.push(sub);
  }
  return out;
}

function readReport(p, kind) {
  if (!p) return null;
  const full = path.resolve(p);
  if (!fs.existsSync(full)) throw new Error(kind + ' report missing: ' + full);
  const report = JSON.parse(fs.readFileSync(full, 'utf8'));
  return { report, sha256: sha256File(full), path: full };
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
const codecsPortDir = path.join(nativeDir, 'codecs-port');
const hasherReportPath = args['hasher-report'] || process.env.MYGOZIP_CODECS_HASHER_REPORT || '';
const formatReportPath = args['format-report'] || process.env.MYGOZIP_CODECS_FORMAT_REPORT || '';

const source = JSON.parse(fs.readFileSync(path.join(nativeDir, 'worker', 'manifest_source.json'), 'utf8'));
const codecsCfg = source.codecs;
if (!codecsCfg) throw new Error('manifest_source.json is missing the codecs metadata block');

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
  'bin/NanaZip.Codecs.so',
  'bin/engine-probe',
  'lib/libNanaZipEngine.a',
]) {
  const full = path.join(outDir, rel);
  const st = fs.statSync(full);
  artifacts[rel] = { sha256: sha256File(full), bytes: st.size };
}

const capsPath = path.resolve(args.caps || path.join(workDir, 'capabilities.json'));
const capabilities = JSON.parse(fs.readFileSync(capsPath, 'utf8'));
const capFormatNames = capabilities.formats.map((f) => f.name);
const capFormatSet = new Set(capFormatNames);
const capHasherNames = capabilities.hashers.map((h) => h.name);
const capHasherSet = new Set(capHasherNames);

const reg = codecsCfg.registration;
if (reg.formatsFinalTarget !== 18 || reg.formatsEnabled !== 15 ||
    reg.formatsFinalTarget !== reg.formatsEnabled + reg.notYet.length ||
    reg.notYet.length !== 3 || reg.enabled.length !== 15) {
  throw new Error('manifest_source codecs.registration must describe target 18, enabled 15, notYet 3');
}
checkProductionCapabilities(capabilities, reg, codecsCfg);
function checkProductionCapabilities(caps, registration, cfg) {
  if (caps.formats.length !== 82) throw new Error('production formats count ' + caps.formats.length + ' != 82');
  if (caps.codecs.length !== 36) throw new Error('production codecs count ' + caps.codecs.length + ' != 36');
  if (caps.hashers.length !== 47) throw new Error('production hashers count ' + caps.hashers.length + ' != 47');
  for (const name of registration.enabled) {
    if (!capFormatSet.has(name)) throw new Error('enabled format missing from production capabilities: ' + name);
  }
  for (const item of registration.notYet) {
    if (capFormatSet.has(item.name)) throw new Error('not-yet format registered in production capabilities: ' + item.name);
  }
  for (const name of cfg.hashers.registeredNew) {
    if (!capHasherSet.has(name)) throw new Error('new hasher missing from production capabilities: ' + name);
  }
  if (cfg.hashers.registeredNew.length !== registration.hashersEnabled) {
    throw new Error('registeredNew hasher list does not match hashersEnabled');
  }
  for (const name of ['.Electron Archive (asar)', '.NET Single File Application', 'GGUF',
    'Linear Executable (LE)', 'New Executable (NE)', 'Package Resource Index (PRI)',
    'ROMFS', 'SafeTensors', 'UFS', 'WebAssembly (WASM)', 'Windows Registry Hive',
    'ZFS', 'ZealFS', 'exFAT', 'littlefs']) {
    if (!capFormatSet.has(name)) throw new Error('missing enabled new format: ' + name);
  }
  for (const name of ['Windows Overlay Filter', 'Windows Storage Spaces', 'Windows Side-by-Side (SxS)']) {
    if (capFormatSet.has(name)) throw new Error('unverified/excluded format registered in production: ' + name);
  }
}

// Hasher projection: keep raw provider count separate from unique algorithm
// names and make duplicates visible instead of silently deduplicating.
const hasherRows = capabilities.hashers.map((h) => ({ name: h.name, digestSize: h.digestSize }));
const hasherNameCounts = new Map();
const hasherPairCounts = new Map();
for (const h of hasherRows) {
  hasherNameCounts.set(h.name, (hasherNameCounts.get(h.name) || 0) + 1);
  const pair = h.name + '/' + h.digestSize;
  hasherPairCounts.set(pair, (hasherPairCounts.get(pair) || 0) + 1);
}
const duplicateNames = [...hasherNameCounts.entries()].filter(([, n]) => n > 1).map(([name, count]) => ({ name, count }));
const duplicateNameSizePairs = [...hasherPairCounts.entries()].filter(([, n]) => n > 1).map(([pair, count]) => ({ pair, count }));
const newHasherSet = new Set(codecsCfg.hashers.registeredNew);
const codecsProviderCount = hasherRows.filter((h) => newHasherSet.has(h.name)).length;
const hasherProviders = {
  rawProviderCount: hasherRows.length,
  uniqueAlgorithmNameCount: hasherNameCounts.size,
  coreProviderCount: hasherRows.length - codecsProviderCount,
  codecsProviderCount,
  distinctDigestSizeCount: new Set(hasherRows.map((h) => h.digestSize)).size,
  duplicateNames,
  duplicateNameSizePairs,
  providers: hasherRows,
  projectionNote: cfg_hasher_note(),
};
function cfg_hasher_note() {
  return 'rawProviderCount counts every registered provider; uniqueAlgorithmNameCount counts distinct names. These 47 raw providers are not 47 independent algorithm families, and 47 unique names is not a claim of 47 independent families either.';
}

const hasherReport = readReport(hasherReportPath, 'hasher');
let verifiedVectors = null;
if (hasherReport) {
  const hr = hasherReport.report;
  const hrErrors = Array.isArray(hr.errors) ? hr.errors.length : hr.errors;
  if (hr.hashers !== 30 || hr.oracle_checks !== 630 || hr.known_vector_checks !== 67 || hrErrors !== 0) {
    throw new Error('hasher report counts mismatch or errors present');
  }
  verifiedVectors = {
    hashers: hr.hashers,
    oracleChecks: hr.oracle_checks,
    knownVectorChecks: hr.known_vector_checks,
    errors: 0,
    reportSha256: hasherReport.sha256,
  };
}
const formatReport = readReport(formatReportPath, 'format');
let formatVerification = null;
if (formatReport) {
  const fr = formatReport.report;
  const s = fr.summary || {};
  if (s.verifiedFixtureEntries !== 17 || s.verifiedHandlerFamilies !== 15 ||
      s.malformedCases !== 35 || s.traversalCases !== 4 || s.errors) {
    throw new Error('format report counts mismatch or errors present');
  }
  formatVerification = {
    verifiedFixtureEntries: s.verifiedFixtureEntries,
    verifiedHandlerFamilies: s.verifiedHandlerFamilies,
    malformedCases: s.malformedCases,
    traversalCases: s.traversalCases,
    errors: s.errors,
    reportSha256: formatReport.sha256,
  };
}

const codecsRoots = {
  prepared: srcDir,
  codecsPort: codecsPortDir,
  mobility: path.join(depsDir, 'Mile.Mobility', 'Mile.Mobility'),
  json: path.join(codecsPortDir, 'third_party', 'mile-json'),
  native: nativeDir,
};
const supportSources = codecsCfg.supportSources.map((item) => {
  if (!(item.root in codecsRoots)) throw new Error('unknown support source root: ' + item.root);
  return { root: item.root, file: item.file, sha256: sha256File(path.join(codecsRoots[item.root], item.file)) };
});
const portSourceRels = new Set(codecsCfg.portSourceFiles);
for (const dir of codecsCfg.portSourceDirs) {
  for (const rel of walkFiles(codecsPortDir, dir)) portSourceRels.add(rel);
}
const portSources = [...portSourceRels].sort().map((file) => ({
  root: 'codecsPort', file, sha256: sha256File(path.join(codecsPortDir, file)),
}));
const overlayPatches = codecsCfg.overlayPatches.map((item) => ({
  file: item.file, upstream: item.upstream, sha256: sha256File(path.join(codecsPortDir, item.file)),
}));
const testScripts = codecsCfg.testScripts.map((file) => ({
  root: 'native', file, sha256: sha256File(path.join(nativeDir, file)),
}));

const k7Cfg = codecsCfg.k7BaseHash;
const k7Source = path.join(codecsPortDir, k7Cfg.source);
const k7BaseHash = {
  backend: k7Cfg.backend,
  source: k7Cfg.source,
  sha256: sha256File(k7Source),
  algorithms: k7Cfg.algorithms.slice(),
  hmac: k7Cfg.hmac,
};
if (verifiedVectors) k7BaseHash.verifiedVectors = verifiedVectors;

const codecsRegistration = {
  formatsFinalTarget: reg.formatsFinalTarget,
  formatsEnabled: reg.formatsEnabled,
  formatsNotYet: reg.notYet.map((item) => ({ name: item.name, reason: item.reason })),
  hashersEnabled: reg.hashersEnabled,
  hashersFinalTarget: reg.hashersFinalTarget,
  enabled: reg.enabled.slice(),
  matrix: '18 final target; 15 enabled with independent fixture-backed worker verification; 3 not yet (WOF and Storage Spaces compiled out as fixture-unverified, SxS excluded as Windows-only).',
};
const codecsModule = {
  artifact: codecsCfg.artifact,
  sourceDir: codecsCfg.sourceDir,
  sourceTreeSha256: hashTree(path.join(srcDir, codecsCfg.sourceDir)),
  supportRoots: {
    prepared: 'prepared source tree',
    codecsPort: 'native/codecs-port',
    mobility: 'Mile.Mobility include tree',
    json: 'native/codecs-port/third_party/mile-json',
  },
  supportSources,
  portSources,
  overlayPatches,
  testScripts,
  license: codecsCfg.license,
  thirdParty: codecsCfg.thirdParty,
  formatReferences: codecsCfg.formatReferences,
  k7BaseHash,
  hasherProviders,
  registration: codecsRegistration,
};
if (formatVerification) codecsModule.formatVerification = formatVerification;

const zsCfg = source.zsCodecs || {};
const zsThirdPartyFallback = [
  { component: 'Brotli', license: 'MIT' },
  { component: 'Kanzi', license: 'Apache-2.0' },
  { component: 'Lizard (Lizard-specific sources: lizard_compress.c, lizard_decompress.c, lizard_frame.c)', license: 'BSD-2-Clause' },
  { component: 'Lizard entropy FSE/HUF subset (5 files under Lizard/entropy; see lizardFseHuf)', license: 'BSD-3-Clause OR GPLv2; BSD-3-Clause selected' },
  { component: 'LZ5', license: 'BSD-2-Clause' },
  { component: 'LZ4', license: 'BSD-2-Clause' },
  { component: 'xxHash', license: 'BSD-2-Clause' },
  { component: 'Zstandard (hist.c only)', license: 'BSD-3-Clause or GPLv2' },
  { component: '7-Zip (NanaZip.ZS.Codecs/SevenZip)', license: '7-Zip License' },
];
let zsLizardFseHuf = null;
if (zsCfg.lizardFseHuf) {
  const lz = zsCfg.lizardFseHuf;
  const lzFiles = (lz.files || []).map((item) => {
    const actual = sha256File(path.join(srcDir, item.file));
    if (item.sha256 && actual !== item.sha256) {
      throw new Error('Lizard FSE/HUF source hash mismatch for ' + item.file + ': ' + actual + ' != ' + item.sha256);
    }
    return { file: item.file, sha256: actual, copyright: item.copyright, license: item.license };
  });
  if (lzFiles.length !== 5) {
    throw new Error('expected exactly 5 compiled Lizard FSE/HUF sources, got ' + lzFiles.length);
  }
  zsLizardFseHuf = {
    upstream: lz.upstream,
    upstreamVersion: lz.upstreamVersion,
    selectedLicense: lz.selectedLicense,
    files: lzFiles,
    otherLizardBsd2Files: (lz.otherLizardBsd2Files || []).slice(),
    upstreamLicenseNote: lz.upstreamLicenseNote,
    licenseText: lz.licenseText,
  };
  if (zsLizardFseHuf.selectedLicense !== 'BSD-3-Clause') {
    throw new Error('Lizard FSE/HUF selectedLicense must be BSD-3-Clause');
  }
}
const zsModule = {
  artifact: zsCfg.artifact || 'bin/NanaZip.ZS.Codecs.so',
  sourceDir: zsCfg.sourceDir || 'NanaZip.ZS.Codecs',
  sourceTreeSha256: hashTree(path.join(srcDir, zsCfg.sourceDir || 'NanaZip.ZS.Codecs')),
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
  license: zsCfg.license || 'licenses/NanaZip-License.md',
  thirdParty: Array.isArray(zsCfg.thirdParty) ? zsCfg.thirdParty : zsThirdPartyFallback,
};
if (zsLizardFseHuf) zsModule.lizardFseHuf = zsLizardFseHuf;

const modules = {
  core: {
    artifact: 'bin/NanaZip.Core.so',
    sourceDir: 'NanaZip.Core',
    sourceTreeSha256: hashTree(path.join(srcDir, 'NanaZip.Core')),
    license: 'licenses/NanaZip-License.md',
  },
  zsCodecs: zsModule,
  codecs: codecsModule,
};

const multiModuleArtifacts = {};
for (const key of ['codecs', 'core', 'zsCodecs']) {
  const m = modules[key];
  multiModuleArtifacts[key] = {
    artifactSha256: artifacts[m.artifact].sha256,
    sourceTreeSha256: m.sourceTreeSha256,
  };
}
const multiModuleHash = sha256(Buffer.from(JSON.stringify(multiModuleArtifacts), 'utf8'));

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
    codecsDefines: ['NO_XXHASH', 'FL2_7ZIP_BUILD', 'ZSTD_LEGACY_SUPPORT', 'ZSTD_MULTITHREAD', 'NO_IMPORT_EXPORT', 'NANAZIP_CODECS_PORTABLE_EXCLUDE_WINDOWS_ONLY'],
    codecsExperimentalEnv: codecsCfg.experimentalEnv,
    codecsGates: 'production compiles WOF and Windows Storage Spaces out; SxS is always compiled out; MYGOZIP_CODECS_INCLUDE_UNVERIFIED=1 is private experimental only and must not be used for the production manifest',
    codecs: {
      registration: 'production',
      formatsFinalTarget: reg.formatsFinalTarget,
      formatsEnabled: reg.formatsEnabled,
      formatsNotYet: reg.notYet.map((item) => item.name),
      experimental: false,
    },
    link: 'libNanaZipEngine.a linked into Go cgo worker; NanaZip.Core.so, NanaZip.ZS.Codecs.so and NanaZip.Codecs.so loaded at runtime',
    codecsLink: 'NanaZip.Codecs.so loaded at runtime beside NanaZip.Core.so and NanaZip.ZS.Codecs.so from the worker module directory',
    notBuilt: ['NanaZip.Universal console front end'],
  },
  modules,
  artifacts,
  licenses: {
    nanazip: { path: 'licenses/NanaZip-License.md', sha256: sha256File(nanazipLicense) },
    mileMobility: { path: 'licenses/Mile.Mobility-License.md', sha256: sha256File(mileLicense) },
    notice: { path: 'licenses/NOTICE.md', sha256: sha256File(noticeLicense) },
  },
  capabilities,
  scopeNotes: source.scopeNotes,
  multiModuleArtifacts,
  multiModuleHash,
};

const outFile = path.join(outDir, 'bin', 'engine-build.json');
fs.writeFileSync(outFile, JSON.stringify(build, null, 2) + '\n');
console.log('wrote ' + outFile + ' multiModuleHash=' + multiModuleHash);
console.log('codecs registration: target=' + reg.formatsFinalTarget + ' enabled=' + reg.formatsEnabled + ' notYet=' + reg.notYet.length);
console.log('hasher providers: raw=' + hasherProviders.rawProviderCount + ' uniqueNames=' + hasherProviders.uniqueAlgorithmNameCount + ' duplicates=' + hasherProviders.duplicateNames.length);
