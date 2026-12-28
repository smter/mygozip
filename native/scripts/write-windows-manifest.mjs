#!/usr/bin/env node
// Writes engine-build.json for a Windows resource directory. It verifies every
// origin DLL and license against the public pin in native/windows/release-pin.json
// before writing the manifest that the worker startup gate consumes.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const NATIVE = path.resolve(HERE, '..');
const ROOT = path.resolve(NATIVE, '..');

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

function readJSON(p) {
  return JSON.parse(fs.readFileSync(p, 'utf8'));
}

function requireRegular(p, what) {
  const st = fs.lstatSync(p);
  if (st.isSymbolicLink()) {
    throw new Error(what + ' must not be a symlink: ' + p);
  }
  if (!st.isFile()) {
    throw new Error(what + ' is not a regular file: ' + p);
  }
  return st.size;
}

function checkPinnedFile(dir, rel, sha, bytes, what) {
  const full = path.join(dir, rel);
  const size = requireRegular(full, what);
  if (size !== bytes) {
    throw new Error(what + ' size mismatch: ' + size + ' != ' + bytes);
  }
  const got = sha256File(full);
  if (got !== sha) {
    throw new Error(what + ' sha256 mismatch: ' + got + ' != ' + sha);
  }
}

const args = parseArgs(process.argv.slice(2));
if (!args.module || !args.origin) {
  throw new Error('usage: write-windows-manifest.mjs --module <dir> --origin <origin-key> [--adapter-mode readOnly|readWrite]');
}
const adapterModes = {
  readOnly: {
    readOnly: true,
    implementedOps: ['init', 'capabilities', 'inspect', 'test'],
    writeOps: [],
    notes: 'Read-only adapter: inspect/test only. extractApproved/createToStage are rejected at runtime even though the Core may report compiled write flags.',
  },
  readWrite: {
    readOnly: false,
    implementedOps: ['init', 'capabilities', 'inspect', 'test', 'extractApproved', 'createToStage'],
    writeOps: ['extractApproved', 'createToStage'],
    notes: 'Staged safe-output adapter: new 7z/zip creation and approved extraction through the inherited SafeFS stage; no path-based legacy writes and no archive modification/incremental update/SFX/split.',
  },
};
const adapterMode = args['adapter-mode'] || 'readOnly';
const adapter = adapterModes[adapterMode];
if (!adapter) {
  throw new Error('unknown adapter mode: ' + adapterMode + ' (expected readOnly or readWrite)');
}
const moduleDir = path.resolve(args.module);
const originKey = args.origin;
const pinPath = path.resolve(args['release-pin'] || path.join(NATIVE, 'windows', 'release-pin.json'));
const pin = readJSON(pinPath);
const source = readJSON(path.join(NATIVE, 'worker', 'manifest_source.json'));

if (source.abiVersion !== 2 || source.protocolVersion !== 1) {
  throw new Error('wincom adapter is pinned to worker ABI 2 / protocol 1; update wincom_manifest_windows.go and this script together');
}
const origin = pin.origins[originKey];
if (!origin) {
  throw new Error('unknown origin key: ' + originKey);
}
if (originKey !== origin.kind + '-' + origin.arch) {
  throw new Error('origin key does not match kind/arch: ' + originKey);
}

fs.mkdirSync(moduleDir, { recursive: true });

const files = [];
for (const f of origin.files) {
  checkPinnedFile(moduleDir, f.name, f.sha256, f.bytes, 'origin file ' + f.name);
  files.push({
    name: f.name,
    role: f.role,
    sha256: f.sha256,
    bytes: f.bytes,
    version: f.version,
    versionSource: f.versionSource,
  });
}

const licenses = {};
for (const key of origin.licenseKeys) {
  const lic = pin.licenses[key];
  if (!lic) {
    throw new Error('release pin has no license ' + key);
  }
  const rel = 'licenses/' + lic.path;
  checkPinnedFile(moduleDir, rel, lic.sha256, lic.bytes, 'license ' + key);
  licenses[key] = { path: rel, sha256: lic.sha256, bytes: lic.bytes };
}

const originSource = {};
if (origin.kind === 'source-built') {
  originSource.winBuildSha256 = origin.winBuildSha256;
} else {
  originSource.bundleSha256 = pin.release.bundle.sha256;
  const pkg = pin.release.packages[origin.arch === 'amd64' ? 'x64' : 'arm64'];
  originSource.msixSha256 = pkg.sha256;
}

const build = {
  schema: 1,
  builtAt: new Date().toISOString(),
  protocolVersion: source.protocolVersion,
  abiVersion: source.abiVersion,
  platform: { os: 'windows', arch: origin.arch },
  upstream: {
    repository: pin.upstream.repository,
    tag: pin.upstream.tag,
    tagObject: pin.upstream.tagObject,
    commit: pin.upstream.commit,
    version: pin.upstream.version,
  },
  origin: {
    kind: origin.kind,
    arch: origin.arch,
    manifestSha256: sha256File(pinPath),
    releasePin: 'native/windows/release-pin.json',
    version: origin.version,
    versionSource: origin.versionSource,
    files: files,
    source: originSource,
    licenseKeys: origin.licenseKeys,
  },
  licenses: licenses,
  adapter: {
    name: 'wincom',
    readOnly: adapter.readOnly,
    implementedOps: adapter.implementedOps,
    writeOps: adapter.writeOps,
    notes: adapter.notes,
  },
};

const outFile = path.join(moduleDir, 'engine-build.json');
fs.writeFileSync(outFile, JSON.stringify(build, null, 2) + '\n');
console.log('wrote ' + outFile + ' origin=' + originKey + ' files=' + files.length + ' licenses=' + Object.keys(licenses).length);
