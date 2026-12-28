#!/usr/bin/env node
// Drives the real engine worker over its framed protocol using an inherited
// safefs stage, so extended-format tests exercise the same production path as
// the host: createToStage, inspect/test/extractApproved.
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { spawn } from 'node:child_process';

const MAX_FRAME = 8 * 1024 * 1024;

function parseArgs(argv) {
  const out = { _: [] };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--')) { out._.push(a); continue; }
    const key = a.slice(2);
    if (key === 'verify') { out.verify = true; continue; }
    if (i + 1 >= argv.length) throw new Error('missing value for ' + a);
    const val = argv[++i];
    if (key === 'input' || key === 'prop') (out[key] ||= []).push(val);
    else out[key] = val;
  }
  return out;
}

function encodeFrame(value) {
  const payload = Buffer.from(JSON.stringify(value), 'utf8');
  const head = Buffer.alloc(4);
  head.writeUInt32BE(payload.length, 0);
  return Buffer.concat([head, payload]);
}

function stageIdentity(fd) {
  const st = fs.fstatSync(fd, { bigint: true });
  const volume = st.dev.toString(16).padStart(16, '0');
  const inode = st.ino.toString(16).padStart(16, '0');
  return 'v1:' + volume + ':' + inode + '0'.repeat(16);
}

class WorkerSession {
  constructor(bin, moduleDir, stageFd) {
    const args = moduleDir ? ['--module-dir', moduleDir] : [];
    const stdio = ['pipe', 'pipe', 'pipe'];
    if (stageFd !== undefined) stdio.push(stageFd);
    this.proc = spawn(bin, args, {
      stdio,
      env: { PATH: process.env.PATH || '/usr/bin:/bin:/usr/sbin:/sbin' },
    });
    this.stderr = '';
    this.buf = Buffer.alloc(0);
    this.queue = [];
    this.waiters = [];
    this.ended = false;
    this.error = null;
    this.proc.stderr.on('data', (d) => { this.stderr += d.toString(); });
    this.proc.stdout.on('data', (d) => { this.buf = Buffer.concat([this.buf, d]); this.drain(); });
    this.proc.stdout.on('end', () => { this.ended = true; this.drain(); });
    this.proc.on('error', (e) => { this.error = e; this.drain(); });
    this.proc.on('exit', () => { this.ended = true; this.drain(); });
  }
  drain() {
    while (this.buf.length >= 4) {
      const len = this.buf.readUInt32BE(0);
      if (!len || len > MAX_FRAME) { this.error = new Error('invalid frame length ' + len); this.buf = Buffer.alloc(0); break; }
      if (this.buf.length < 4 + len) break;
      const payload = this.buf.subarray(4, 4 + len);
      this.buf = this.buf.subarray(4 + len);
      let msg;
      try { msg = JSON.parse(payload.toString('utf8')); } catch (e) { this.error = e; break; }
      if (this.waiters.length) this.waiters.shift().resolve(msg); else this.queue.push(msg);
    }
    this.flush();
  }
  flush() {
    while (this.waiters.length && (this.queue.length || this.error || this.ended)) {
      const w = this.waiters.shift();
      if (this.queue.length) w.resolve(this.queue.shift());
      else if (this.error) w.reject(this.error);
      else w.reject(new Error('worker stdout ended' + (this.stderr ? ': ' + this.stderr.trim() : '')));
    }
  }
  next() {
    if (this.queue.length) return Promise.resolve(this.queue.shift());
    if (this.error) return Promise.reject(this.error);
    if (this.ended) return Promise.reject(new Error('worker stdout ended' + (this.stderr ? ': ' + this.stderr.trim() : '')));
    return new Promise((resolve, reject) => { this.waiters.push({ resolve, reject }); this.flush(); });
  }
  send(msg) { this.proc.stdin.write(encodeFrame(msg)); }
  async wait(id) {
    for (;;) {
      const m = await this.next();
      if (m.type === 'done' && m.id === id) return m;
      if (m.type === 'error' && m.id === id) throw new Error(m.code + ': ' + m.message);
      if (m.type === 'prompt') throw new Error('unexpected password prompt: ' + m.kind);
    }
  }
  async close() {
    try { this.proc.stdin.end(); } catch {}
    await Promise.race([
      new Promise((resolve) => this.proc.once('exit', resolve)),
      new Promise((resolve) => setTimeout(resolve, 2000)),
    ]);
    try { this.proc.kill('SIGKILL'); } catch {}
  }
}

async function connect(bin, moduleDir, stageFd) {
  const w = new WorkerSession(bin, moduleDir, stageFd);
  w.send({ type: 'hello', protocol: 1, client: 'mygozip-extended-codecs-test', appVersion: 'test' });
  const ack = await w.next();
  if (ack.type !== 'helloAck') throw new Error('handshake failed: ' + JSON.stringify(ack));
  return { w, ack };
}

function sha256File(p) { return crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex'); }

function verifyCaps(caps, manifest, moduleDir) {
  const errors = [];
  const format = (name) => caps.formats.find((f) => f.name === name);
  for (const [name, ext] of [['brotli', 'br'], ['lz4', 'lz4'], ['lz5', 'lz5'], ['lizard', 'liz'], ['zstd', 'zst']]) {
    const f = format(name);
    if (!f) { errors.push('missing format ' + name); continue; }
    if (!f.canExtract || !f.canUpdate) errors.push('format ' + name + ' lacks read/write flags');
    if (!f.extensions.includes(ext)) errors.push('format ' + name + ' lacks extension ' + ext);
  }
  for (const name of ['BROTLI', 'LZ4', 'LZ5', 'LIZARD', 'KANZI', 'ZSTD', 'LZMA2', 'BZip2', 'Deflate', 'AES256CBC']) {
    const c = caps.codecs.find((x) => x.name === name);
    if (!c) { errors.push('missing codec ' + name); continue; }
    if (!c.canEncode || !c.canDecode) errors.push('codec ' + name + ' lacks encode/decode');
  }
  for (const name of ['CRC32', 'SHA256', 'SHA1']) {
    if (!caps.hashers.find((x) => x.name === name)) errors.push('missing hasher ' + name);
  }
  if (caps.formats.length < 67) errors.push('formats count ' + caps.formats.length + ' < 67');
  if (caps.codecs.length < 36) errors.push('codecs count ' + caps.codecs.length + ' < 36');
  if (caps.hashers.length < 17) errors.push('hashers count ' + caps.hashers.length + ' < 17');
  const b = manifest && manifest.build;
  if (!b) errors.push('helloAck manifest missing build');
  else {
    if (b.upstream?.tag !== '7.0.1935.0') errors.push('manifest upstream tag ' + b.upstream?.tag);
    if (b.upstream?.commit !== 'b41904d1c7d5ea8401af91b107f8f6c9411d3df5') errors.push('manifest upstream commit ' + b.upstream?.commit);
    if (b.flags?.notBuilt?.includes('NanaZip.ZS.Codecs')) errors.push('manifest still lists ZS as not built');
    if (!b.modules?.zsCodecs?.sourceTreeSha256) errors.push('manifest missing zsCodecs source hash');
    const art = b.artifacts?.['bin/NanaZip.ZS.Codecs.so'];
    if (!art?.sha256) errors.push('manifest missing ZS artifact hash');
    else {
      const actual = sha256File(path.join(moduleDir, 'NanaZip.ZS.Codecs.so'));
      if (actual !== art.sha256) errors.push('ZS artifact hash differs from manifest');
    }
  }
  if (errors.length) throw new Error('capability/manifest verification failed: ' + errors.join('; '));
  return { formats: caps.formats.length, codecs: caps.codecs.length, hashers: caps.hashers.length, zsModule: manifest.build.modules.zsCodecs.artifact };
}

async function cmdCaps(args) {
  const bin = args.worker;
  const moduleDir = args['module-dir'] || path.dirname(bin);
  const { w, ack } = await connect(bin, moduleDir);
  try {
    let checked = null;
    if (args.verify) checked = verifyCaps(ack.capabilities, ack.manifest, moduleDir);
    process.stdout.write(JSON.stringify({
      protocol: ack.protocol,
      abiVersion: ack.abiVersion,
      checked,
      capabilities: ack.capabilities,
      manifestBuild: ack.manifest?.build,
    }, null, 2) + '\n');
  } finally { await w.close(); }
}

async function cmdCreate(args) {
  const bin = args.worker;
  const moduleDir = args['module-dir'] || path.dirname(bin);
  const stage = path.resolve(args.stage);
  const fd = fs.openSync(stage, 'r');
  const identity = stageIdentity(fd);
  let session;
  try {
    session = await connect(bin, moduleDir, fd);
    const w = session.w;
    const props = (args.prop || []).map((p) => { const i = p.indexOf('='); return { name: p.slice(0, i), value: p.slice(i + 1) }; });
    w.send({
      type: 'createToStage', id: 1, stageFd: 3, stageIdentity: identity,
      archive: args.archive, format: args.format, inputs: args.input || [], properties: props,
    });
    const done = await w.wait(1);
    if (done.status !== 'ok') throw new Error('createToStage status ' + done.status + ': ' + (done.message || ''));
    const archivePath = path.join(stage, args.archive);
    if (!fs.existsSync(archivePath)) throw new Error('archive was not staged: ' + archivePath);
    process.stdout.write(JSON.stringify({ status: done.status, archivePath, bytes: fs.statSync(archivePath).size, fileCount: done.fileCount }, null, 2) + '\n');
  } finally {
    if (session) await session.w.close();
    fs.closeSync(fd);
  }
}

function listFiles(root, rel = '') {
  const out = [];
  for (const ent of fs.readdirSync(path.join(root, rel), { withFileTypes: true })) {
    const r = rel ? rel + '/' + ent.name : ent.name;
    if (ent.isDirectory()) out.push(...listFiles(root, r));
    else out.push(r);
  }
  return out.sort();
}

async function cmdExtract(args) {
  const bin = args.worker;
  const moduleDir = args['module-dir'] || path.dirname(bin);
  const stage = path.resolve(args.stage);
  const archive = path.resolve(args.archive);
  const fd = fs.openSync(stage, 'r');
  const identity = stageIdentity(fd);
  let session;
  try {
    session = await connect(bin, moduleDir, fd);
    const w = session.w;
    w.send({ type: 'inspect', id: 1, path: archive });
    const inspected = await w.wait(1);
    if (inspected.status !== 'ok' || !inspected.archive) throw new Error('inspect status ' + inspected.status + ': ' + (inspected.message || ''));
    const items = inspected.archive.items || [];
    w.send({ type: 'test', id: 2, path: archive });
    const tested = await w.wait(2);
    if (tested.status !== 'ok') throw new Error('test status ' + tested.status + ': ' + (tested.message || ''));
    const entries = items.map((it, index) => {
      const e = { index, path: it.path, kind: it.isDirectory ? 'dir' : (it.symlinkTarget ? 'symlink' : 'file') };
      if (it.symlinkTarget) e.linkTarget = it.symlinkTarget;
      return e;
    });
    w.send({ type: 'extractApproved', id: 3, path: archive, stageFd: 3, stageIdentity: identity, entries });
    const done = await w.wait(3);
    if (done.status !== 'ok') throw new Error('extractApproved status ' + done.status + ': ' + (done.message || ''));
    process.stdout.write(JSON.stringify({
      status: done.status, format: inspected.archive.format, itemCount: items.length,
      entries, files: listFiles(stage), fileCount: done.fileCount,
    }, null, 2) + '\n');
  } finally {
    if (session) await session.w.close();
    fs.closeSync(fd);
  }
}

const args = parseArgs(process.argv.slice(2));
const command = args._[0];
try {
  if (!args.worker) throw new Error('--worker is required');
  if (command === 'caps') await cmdCaps(args);
  else if (command === 'create') await cmdCreate(args);
  else if (command === 'extract') await cmdExtract(args);
  else throw new Error('usage: worker-driver.mjs caps|create|extract [options]');
} catch (err) {
  process.stderr.write('worker-driver: ' + (err && err.message ? err.message : String(err)) + '\n');
  process.exit(1);
}