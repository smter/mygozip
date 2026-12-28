#!/usr/bin/env node
// Deterministic mixed compressible/incompressible fixture for extended codec tests.
import fs from 'node:fs';
const out = process.argv[2];
if (!out) { process.stderr.write('usage: make-fixture.mjs <output>\n'); process.exit(2); }
const lines = [];
for (let i = 0; i < 20000; i++) lines.push('line ' + i + ': the quick brown fox jumps over the lazy dog 0123456789\n');
const text = Buffer.from(lines.join(''), 'utf8');
const binary = Buffer.alloc(65536);
for (let i = 0; i < binary.length; i++) binary[i] = (i * 37 + (i >> 4) * 11) & 0xff;
fs.writeFileSync(out, Buffer.concat([text, binary]));