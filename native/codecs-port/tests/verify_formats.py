#!/usr/bin/env python3
"""End-to-end verification for the portable NanaZip.Codecs read-only formats.

Runs the real worker protocol (inspect + test + extractApproved) through
native/extensions/tests/worker-driver.mjs and checks:

  * the 17 verified fixture entries in expected.json covering 15 handler
    families (format name, entries, file paths and SHA-256/content oracles);
  * malformed variants (corrupt header, truncation, random bytes, empty input)
    do not crash the worker and do not publish outside the stage;
  * path-traversal archives are rejected or sanitised by the safefs stage.

Usage:
  python3 native/codecs-port/tests/verify_formats.py \
      --driver native/extensions/tests/worker-driver.mjs \
      --worker tmp/.../engine-worker --module-dir tmp/.../bin \
      --fixtures tmp/.../fixtures --work tmp/.../format-work \
      --json-out tmp/.../format-report.json

The fixture files and independent oracles are documented in expected.json and
in native/codecs-port/README.md. WOF and Windows Storage Spaces have no
portable fixture yet and are therefore not registered in production; SxS is
Windows-only and is not registered either. See README.md for the 18-format
final target matrix.
"""

import argparse
import hashlib
import json
import os
import shutil
import struct
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
EXPECTED_PATH = os.path.join(HERE, 'expected.json')


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def xor_magic(data, count=32):
    b = bytearray(data[:count])
    for i in range(len(b)):
        b[i] ^= 0xA5
    return bytes(b)


def write_bad(work, name, kind, raw):
    path = os.path.join(work, 'bad', name + '-' + kind + '.bin')
    if kind == 'empty':
        data = b''
    elif kind == 'random':
        data = bytes((i * 37 + 11) % 256 for i in range(512))
    elif kind == 'magic':
        data = xor_magic(raw)
    elif kind == 'truncate':
        data = raw
    else:
        raise ValueError(kind)
    with open(path, 'wb') as f:
        f.write(data)
    return path


def list_files(root):
    out = {}
    for dirpath, _, names in os.walk(root):
        for n in names:
            full = os.path.join(dirpath, n)
            rel = os.path.relpath(full, root).replace(os.sep, '/')
            with open(full, 'rb') as f:
                out[rel] = f.read()
    return out


def run_driver(args, archive, stage, timeout=180):
    cmd = ['node', args.driver, 'extract', '--worker', args.worker,
           '--module-dir', args.module_dir, '--archive', archive,
           '--stage', stage]
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    return p


def crash_marker(p):
    text = (p.stdout or '') + (p.stderr or '')
    markers = ['SIGSEGV', 'SIGABRT', 'SIGBUS', 'signal arrived', 'panic:']
    return next((m for m in markers if m in text), None)


def decode_registry(path):
    raw = open(path, 'rb').read()
    if raw.startswith(b'\xff\xfe'):
        raw = raw[2:]
    if raw.endswith(b'\x00\x00'):
        raw = raw[:-2]
    return raw.decode('utf-16-le')


def ne_segments(path):
    """Independent NE segment reader used as the oracle for the Win16asm build."""
    data = open(path, 'rb').read()
    base = struct.unpack_from('<I', data, 0x3C)[0]
    if data[base:base + 2] != b'NE':
        raise ValueError('not NE')
    cseg, cmod, cbnrestab, segtab = struct.unpack_from('<HHHH', data, base + 0x1C)
    shift = struct.unpack_from('<H', data, base + 0x32)[0] or 9
    out = {}
    for i in range(cseg):
        sector, length, flags, minalloc = struct.unpack_from(
            '<HHHH', data, base + segtab + i * 8)
        if not sector:
            continue
        off = sector << shift
        size = length or 0x10000
        suffix = '' if flags & 8 else ('.data' if flags & 1 else '.text')
        out['Segment%d%s' % (i + 1, suffix)] = data[off:off + size]
    return out


def build_traversal(work):
    cases = []
    # asar with an escaping relative path.
    payload = b'escape'
    meta = {'files': {'../escape.txt': {'size': len(payload), 'offset': '0'}}}
    js = json.dumps(meta, separators=(',', ':')).encode()
    hdr = struct.pack('<4I', 4, 4 + len(js), len(js), len(js)) + js
    pad = (-len(hdr)) % 4
    p = os.path.join(work, 'traversal.asar')
    with open(p, 'wb') as f:
        f.write(hdr + b'\0' * pad + payload)
    cases.append(('asar', p, 'reject'))

    # .NET single-file bundle with a escaping relative path.
    sig = bytes([0x8b, 0x12, 0x02, 0xb9, 0x6a, 0x61, 0x20, 0x38,
                 0x72, 0x7b, 0x93, 0x02, 0x14, 0xd7, 0xa0, 0x32,
                 0x13, 0xf5, 0xb9, 0xe6, 0xef, 0xae, 0x33, 0x18,
                 0xee, 0x3b, 0x2d, 0xce, 0x24, 0xb3, 0x6a, 0xae])

    def bstr(s):
        b = s.encode()
        return bytes([len(b)]) + b

    def bundle(path, relname):
        content = b'escape2'
        out = bytearray(b'MZ' + b'\0' * 62)
        off = len(out)
        out.extend(content)
        hop = len(out)
        out.extend(b'\0' * 8)
        sigpos = len(out)
        out.extend(sig)
        hoff = len(out)
        struct.pack_into('<Q', out, hop, hoff)
        m = bytearray(struct.pack('<III', 1, 0, 1))
        m.extend(bstr('Traversal/1'))
        m.extend(struct.pack('<QQB', off, len(content), 0))
        m.extend(bstr(relname))
        out.extend(m)
        with open(path, 'wb') as f:
            f.write(out)

    p = os.path.join(work, 'traversal-relative.bundle')
    bundle(p, '../escape.txt')
    cases.append(('dotnet-relative', p, 'reject'))
    p = os.path.join(work, 'traversal-absolute.bundle')
    bundle(p, '/tmp/mygozip-escape.txt')
    cases.append(('dotnet-absolute', p, 'reject'))

    # SafeTensors with a tensor name that would escape if used verbatim.
    meta = {'../escape': {'dtype': 'U8', 'shape': [4], 'data_offsets': [0, 4]}}
    hb = json.dumps(meta, separators=(',', ':')).encode()
    p = os.path.join(work, 'traversal.safetensors')
    with open(p, 'wb') as f:
        f.write(struct.pack('<Q', len(hb)) + hb + b'ABCD')
    cases.append(('safetensors', p, 'sanitise'))
    return cases


def verify_success(args, name, spec, out, errors):
    fixture = os.path.join(args.fixtures, spec['fixture'])
    stage = os.path.join(args.work, 'stages', name)
    shutil.rmtree(stage, ignore_errors=True)
    os.makedirs(stage)
    p = run_driver(args, fixture, stage)
    if p.returncode != 0:
        errors.append('%s: driver failed: %s' % (name, (p.stderr or p.stdout).strip()[:240]))
        return
    try:
        d = json.loads(p.stdout)
    except Exception:
        errors.append('%s: non-JSON driver output: %s' % (name, p.stdout[:160]))
        return
    if d.get('status') != 'ok':
        errors.append('%s: status %r' % (name, d.get('status')))
        return
    if d.get('format') != spec['format']:
        errors.append('%s: format %r != %r' % (name, d.get('format'), spec['format']))
    got_entries = [(e['path'], e['kind']) for e in d.get('entries', [])]
    exp_entries = [tuple(x) for x in spec['entries']]
    if sorted(got_entries) != sorted(exp_entries):
        errors.append('%s: entries %r != %r' % (name, got_entries, exp_entries))
    files = list_files(stage)
    exp_files = spec['files']
    if sorted(files) != sorted(exp_files):
        errors.append('%s: files %r != %r' % (name, sorted(files), sorted(exp_files)))
    for rel, meta in exp_files.items():
        if rel not in files:
            continue
        if sha256(files[rel]) != meta['sha256'] or len(files[rel]) != meta['bytes']:
            errors.append('%s: content mismatch %s' % (name, rel))
    # Content oracles that are independent of the handler's own output hash.
    if name == 'registry':
        exp = spec.get('registryValues', {})
        for rel, value in exp.items():
            path = os.path.join(stage, rel)
            if not os.path.exists(path):
                continue
            if rel.endswith('REG_SZ') or rel.endswith('REG_EXPAND_SZ'):
                got = decode_registry(path)
            else:
                got = open(path, 'rb').read().decode('utf-8', 'replace')
            if got != value:
                errors.append('registry: %s decoded %r != %r' % (rel, got, value))
    if name == 'zfs':
        path = os.path.join(stage, 'file.txt')
        if os.path.exists(path) and open(path, 'rb').read() != b'hello zfs xattrs\n':
            errors.append('zfs: file.txt content mismatch')
    if name == 'pri':
        raw = open(fixture, 'rb').read()
        path = os.path.join(stage, 'Files/WinUIEditor/Themes/Generic.xbf')
        if os.path.exists(path) and open(path, 'rb').read() not in raw:
            errors.append('pri: extracted XBF not present verbatim in the PRI')
    if name == 'ne':
        try:
            segs = ne_segments(fixture)
            got = {}
            for rel in ('Segment1.text', 'Segment2.data'):
                pth = os.path.join(stage, rel)
                if os.path.exists(pth):
                    got[rel] = open(pth, 'rb').read()
            if got != segs:
                errors.append('ne: independent NE parser mismatch')
        except Exception as e:
            errors.append('ne: oracle error %s' % e)
    out[name] = {'format': d.get('format'), 'entries': got_entries,
                 'files': len(files), 'sha256': {
                     k: sha256(v) for k, v in files.items()}}


def verify_malformed(args, fixtures, out, errors):
    # name -> [(kind, size-or-None, expected)]; "fail" means inspect/test/extract
    # must fail; "bounded" means either fails or opens without escaping.
    cases = {
        'asar': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'safetensors': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'gguf': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'littlefs': [('truncate', None, 'fail')],
        'wasm': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'exfat': [('magic', None, 'fail'), ('truncate', 1 << 20, 'fail')],
        'romfs': [('magic', None, 'fail'), ('truncate', None, 'fail'),
                  ('declared-too-big', None, 'fail'),
                  ('root-bad-next', None, 'fail'),
                  ('root-truncated', None, 'fail'),
                  ('hardlink-bad', None, 'fail')],
        'ufs1': [('truncate', 4096, 'fail')],
        'ufs2': [('truncate', 4096, 'fail')],
        'registry': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'pri': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'zfs': [('magic', None, 'fail'), ('truncate', 1024 * 1024, 'fail')],
        'ne': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'zealfs': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'le': [('magic', None, 'fail'), ('truncate', None, 'fail')],
        'dotnet': [('magic', None, 'fail'), ('truncate', None, 'fail')],
    }
    bad_work = os.path.join(args.work, 'bad')
    os.makedirs(bad_work, exist_ok=True)
    results = []
    for name, specs in cases.items():
        raw = open(os.path.join(args.fixtures, fixtures[name]['fixture']), 'rb').read()
        for kind, size, expected in specs:
            if kind == 'magic':
                variant = xor_magic(raw, 32)
            elif kind == 'truncate':
                n = size if size is not None else max(64, len(raw) // 2)
                variant = raw[:n]
            elif kind == 'declared-too-big':
                # Declared FullSize exceeds the bytes actually present.
                b = bytearray(raw)
                struct.pack_into('>I', b, 8, 4096)
                variant = bytes(b)
            elif kind in ('root-bad-next', 'root-truncated', 'hardlink-bad'):
                empty = bytearray(open(os.path.join(
                    args.fixtures, fixtures['romfs-empty']['fixture']), 'rb').read())
                if kind == 'root-bad-next':
                    # Root chain claims a next inode at the declared end.
                    struct.pack_into('>I', empty, 8, 64)
                elif kind == 'root-truncated':
                    # Declared size leaves no room for the root inode header.
                    struct.pack_into('>I', empty, 8, 40)
                else:
                    # Hardlink target outside the declared filesystem.
                    struct.pack_into('>I', empty, 0x44, 0xfffffff0)
                variant = bytes(empty)
            else:
                variant = raw
            path = os.path.join(bad_work, '%s-%s.bin' % (name, kind))
            with open(path, 'wb') as f:
                f.write(variant)
            stage = os.path.join(args.work, 'bad-stage', name + '-' + kind)
            shutil.rmtree(stage, ignore_errors=True)
            os.makedirs(stage)
            p = run_driver(args, path, stage)
            crash = crash_marker(p)
            escape = [x for x in os.listdir(args.work) if x.startswith('escape')]
            rec = {'format': name, 'case': kind, 'expected': expected,
                   'returncode': p.returncode,
                   'message': (p.stderr or p.stdout).strip().split('\n')[0][:160],
                   'crash': crash, 'escaped': bool(escape)}
            results.append(rec)
            if crash:
                errors.append('%s/%s: worker crash: %s' % (name, kind, crash))
            if escape:
                errors.append('%s/%s: file escaped stage: %r' % (name, kind, escape))
            if expected == 'fail' and p.returncode == 0:
                errors.append('%s/%s: malformed input was accepted' % (name, kind))
            if expected == 'bounded':
                pass
    for kind in ('empty', 'random'):
        path = os.path.join(bad_work, 'global-' + kind + '.bin')
        with open(path, 'wb') as f:
            f.write(b'' if kind == 'empty' else bytes((i * 37 + 11) % 256 for i in range(512)))
        stage = os.path.join(args.work, 'bad-stage', 'global-' + kind)
        shutil.rmtree(stage, ignore_errors=True)
        os.makedirs(stage)
        p = run_driver(args, path, stage)
        rec = {'format': '*', 'case': kind, 'expected': 'fail',
               'returncode': p.returncode,
               'message': (p.stderr or p.stdout).strip().split('\n')[0][:160],
               'crash': crash_marker(p),
               'escaped': bool([x for x in os.listdir(args.work) if x.startswith('escape')])}
        results.append(rec)
        if rec['crash']:
            errors.append('global/%s: worker crash: %s' % (kind, rec['crash']))
        if p.returncode == 0:
            errors.append('global/%s: unexpected archive' % kind)
    out['malformed'] = results


def verify_traversal(args, out, errors):
    work = os.path.join(args.work, 'traversal')
    shutil.rmtree(work, ignore_errors=True)
    os.makedirs(work)
    results = []
    for name, path, mode in build_traversal(work):
        stage = os.path.join(work, 'stage-' + name)
        os.makedirs(stage)
        p = run_driver(args, path, stage)
        crash = crash_marker(p)
        # A traversal fixture must never create a file outside its stage.
        escaped = []
        for dirpath, dirnames, filenames in os.walk(work):
            if os.path.abspath(dirpath).startswith(os.path.abspath(stage)):
                continue
            for fn in filenames:
                if fn.startswith('escape') or fn.startswith('mygozip-escape'):
                    escaped.append(os.path.join(dirpath, fn))
        outside = []
        for rel, data in list_files(stage).items():
            real = os.path.realpath(os.path.join(stage, rel))
            if not real.startswith(os.path.realpath(stage) + os.sep):
                outside.append(rel)
        if mode == 'reject' and p.returncode == 0:
            errors.append('traversal/%s: was accepted' % name)
        if mode == 'sanitise':
            if p.returncode != 0:
                errors.append('traversal/%s: unexpectedly failed' % name)
            else:
                d = json.loads(p.stdout)
                bad = [e['path'] for e in d.get('entries', [])
                       if '..' in e['path'].split('/') or e['path'].startswith('/')]
                if bad:
                    errors.append('traversal/%s: unsafe paths %r' % (name, bad))
        if crash:
            errors.append('traversal/%s: worker crash: %s' % (name, crash))
        if escaped or outside:
            errors.append('traversal/%s: escaped=%r outside=%r' % (name, escaped, outside))
        results.append({'case': name, 'mode': mode, 'returncode': p.returncode,
                        'message': (p.stderr or p.stdout).strip().split('\n')[0][:160],
                        'escaped': escaped, 'outside': outside, 'crash': crash})
    out['traversal'] = results


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--driver', required=True)
    ap.add_argument('--worker', required=True)
    ap.add_argument('--module-dir', required=True)
    ap.add_argument('--fixtures', required=True)
    ap.add_argument('--work', required=True)
    ap.add_argument('--json-out', required=True)
    ap.add_argument('--only', default='')
    args = ap.parse_args()
    args.driver = os.path.abspath(args.driver)
    args.worker = os.path.abspath(args.worker)
    args.module_dir = os.path.abspath(args.module_dir)
    args.fixtures = os.path.abspath(args.fixtures)
    args.work = os.path.abspath(args.work)
    shutil.rmtree(args.work, ignore_errors=True)
    os.makedirs(args.work)

    expected = json.load(open(EXPECTED_PATH, encoding='utf-8'))
    only = set(filter(None, args.only.split(',')))
    errors = []
    out = {'verified': {}, 'unverified': {
        'Windows Overlay Filter': 'not registered in production: fixture-unverified; kept in source for private experimental builds',
        'Windows Storage Spaces': 'not registered in production: fixture-unverified; kept in source for private experimental builds',
        'Windows Side-by-Side (SxS)': 'not registered on POSIX: needs Windows compressapi LZMS + msdelta',
    }}
    for name, spec in expected.items():
        if only and name not in only:
            continue
        verify_success(args, name, spec, out['verified'], errors)
    if not only:
        verify_malformed(args, expected, out, errors)
        verify_traversal(args, out, errors)
    out['errors'] = errors
    out['summary'] = {
        'verifiedFixtureEntries': len(out['verified']),
        'verifiedHandlerFamilies': len({v['format'] for v in out['verified'].values()}),
        'malformedCases': len(out.get('malformed', [])),
        'traversalCases': len(out.get('traversal', [])),
        'errors': len(errors),
    }
    with open(args.json_out, 'w', encoding='utf-8') as f:
        json.dump(out, f, indent=1, ensure_ascii=False)
    print(json.dumps(out['summary']))
    for e in errors:
        print('ERROR:', e)
    return 1 if errors else 0


if __name__ == '__main__':
    sys.exit(main())
