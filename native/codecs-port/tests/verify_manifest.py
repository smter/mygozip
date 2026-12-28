#!/usr/bin/env python3
"""Verify the multi-module engine-build.json for the portable Codecs module.

Checks artifact hashes, the codecs source tree / support / port / overlay /
test-script hashes, the live production capability snapshot (82 formats, 36
codecs, 47 hashers), the 18-target / 15-enabled / 3-not-yet registration
matrix, the raw-vs-unique hasher projection, the K7BaseHash attributes, and the
recorded hasher/format verification reports. With --experimental-caps it also
checks the explicitly experimental build (84 formats, WOF and Storage Spaces
present, SxS absent) without changing the production manifest requirement.
Usage is described in native/codecs-port/README.md.
"""

import argparse
import hashlib
import json
import os
import sys


def sha_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for chunk in iter(lambda: f.read(1 << 20), b''):
            h.update(chunk)
    return h.hexdigest()


def sha_bytes(data):
    return hashlib.sha256(data).hexdigest()


def hash_tree(base):
    h = hashlib.sha256()

    def walk(cur, rel):
        for name in sorted(os.listdir(cur)):
            if name == '.git':
                continue
            full = os.path.join(cur, name)
            sub = rel + '/' + name if rel else name
            if os.path.isdir(full):
                walk(full, sub)
            elif os.path.isfile(full):
                h.update((sub + '\0').encode())
                with open(full, 'rb') as f:
                    for chunk in iter(lambda: f.read(1 << 20), b''):
                        h.update(chunk)
                h.update(b'\0')

    walk(base, '')
    return h.hexdigest()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--manifest', required=True)
    ap.add_argument('--engine-dir', required=True,
                    help='directory containing bin/ and lib/ (artifact paths are relative to it)')
    ap.add_argument('--source', required=True, help='prepared NanaZip source tree')
    ap.add_argument('--codecs-port', required=True, help='native/codecs-port')
    ap.add_argument('--mobility', required=True, help='Mile.Mobility include tree')
    ap.add_argument('--native', default='', help='native/ tree (defaults to parent of --codecs-port)')
    ap.add_argument('--caps', required=True, help='live production --dump-capabilities JSON')
    ap.add_argument('--hasher-report', required=True)
    ap.add_argument('--format-report', required=True)
    ap.add_argument('--experimental-caps', default='',
                    help='optional live experimental --dump-capabilities JSON (84 formats)')
    ap.add_argument('--json-out', default='')
    args = ap.parse_args()
    native = args.native or os.path.dirname(os.path.abspath(args.codecs_port.rstrip('/')))
    errors = []
    d = json.load(open(args.manifest, encoding='utf-8'))
    eng = args.engine_dir
    for key, meta in d.get('artifacts', {}).items():
        p = os.path.join(eng, key)
        if not os.path.isfile(p):
            errors.append('artifact missing: ' + key)
            continue
        if sha_file(p) != meta['sha256'] or os.path.getsize(p) != meta['bytes']:
            errors.append('artifact hash/size mismatch: ' + key)
    mods = d.get('modules', {})
    for name in ('core', 'zsCodecs', 'codecs'):
        if name not in mods:
            errors.append('missing module ' + name)
            continue
        p = os.path.join(eng, mods[name]['artifact'])
        if not os.path.isfile(p):
            errors.append('module artifact missing: ' + name)
        elif sha_file(p) != d.get('artifacts', {}).get(mods[name]['artifact'], {}).get('sha256'):
            errors.append('module artifact hash differs from artifacts map: ' + name)
    codecs = mods.get('codecs', {})
    roots = {
        'prepared': args.source,
        'codecsPort': args.codecs_port,
        'mobility': args.mobility,
        'json': os.path.join(args.codecs_port, 'third_party/mile-json'),
        'native': native,
    }
    src = os.path.join(args.source, codecs.get('sourceDir', 'NanaZip.Codecs'))
    if hash_tree(src) != codecs.get('sourceTreeSha256'):
        errors.append('codecs sourceTreeSha256 mismatch')
    for item in codecs.get('supportSources', []):
        root = item.get('root')
        if root not in roots:
            errors.append('unknown support source root: %r' % root)
            continue
        p = os.path.join(roots[root], item['file'])
        if not os.path.isfile(p) or sha_file(p) != item['sha256']:
            errors.append('support source mismatch: %s/%s' % (root, item['file']))
    for item in codecs.get('portSources', []):
        root = item.get('root')
        if root not in roots:
            errors.append('unknown port source root: %r' % root)
            continue
        p = os.path.join(roots[root], item['file'])
        if not os.path.isfile(p) or sha_file(p) != item['sha256']:
            errors.append('port source mismatch: ' + item['file'])
    for item in codecs.get('testScripts', []):
        root = item.get('root')
        if root not in roots:
            errors.append('unknown test script root: %r' % root)
            continue
        p = os.path.join(roots[root], item['file'])
        if not os.path.isfile(p) or sha_file(p) != item['sha256']:
            errors.append('test script mismatch: ' + item['file'])
    expected_patches = {
        'overlay/NanaZip.Codecs.patch': 'NanaZip.Codecs.cpp',
        'overlay/patches/Ufs.patch': 'NanaZip.Codecs.Archive.Ufs.cpp',
        'overlay/patches/Romfs.patch': 'NanaZip.Codecs.Archive.Romfs.cpp',
        'overlay/patches/WebAssembly.patch': 'NanaZip.Codecs.Archive.WebAssembly.cpp',
        'overlay/patches/ElectronAsar.patch': 'NanaZip.Codecs.Archive.ElectronAsar.cpp',
        'overlay/patches/Zfs.patch': 'NanaZip.Codecs.Archive.Zfs.cpp',
        'overlay/patches/Pri.patch': 'NanaZip.Codecs.Archive.Pri.cpp',
    }
    seen_patches = {}
    for item in codecs.get('overlayPatches', []):
        p = os.path.join(args.codecs_port, item['file'])
        if not os.path.isfile(p) or sha_file(p) != item['sha256']:
            errors.append('overlay patch mismatch: ' + item['file'])
        seen_patches[item['file']] = item.get('upstream')
    if seen_patches != expected_patches:
        errors.append('overlay patch inventory mismatch: %r' % seen_patches)
    # License file hashes and the ZS Lizard/FSE-HUF attribution split.
    for key, meta in d.get('licenses', {}).items():
        lp = os.path.join(eng, meta.get('path', ''))
        if not os.path.isfile(lp) or sha_file(lp) != meta.get('sha256'):
            errors.append('license file hash mismatch: ' + key)
    notice_text = ''
    notice_path = os.path.join(eng, 'licenses', 'NOTICE.md')
    if os.path.isfile(notice_path):
        notice_text = open(notice_path, encoding='utf-8').read()
    zs = mods.get('zsCodecs', {})
    lz = zs.get('lizardFseHuf', {})
    if lz.get('selectedLicense') != 'BSD-3-Clause':
        errors.append('Lizard FSE/HUF selectedLicense must be BSD-3-Clause')
    lz_files = lz.get('files', [])
    if len(lz_files) != 5:
        errors.append('Lizard FSE/HUF file count must be 5, got %d' % len(lz_files))
    for item in lz_files:
        rel = item.get('file', '')
        fp = os.path.join(args.source, rel)
        if not rel.startswith('NanaZip.ZS.Codecs/Lizard/entropy/') or not os.path.isfile(fp):
            errors.append('Lizard FSE/HUF source missing/outside Lizard/entropy: ' + rel)
            continue
        if sha_file(fp) != item.get('sha256'):
            errors.append('Lizard FSE/HUF source hash mismatch: ' + rel)
        if 'Yann Collet' not in item.get('copyright', '') or 'Facebook' not in item.get('copyright', ''):
            errors.append('Lizard FSE/HUF copyright missing Yann Collet/Facebook: ' + rel)
        if 'BSD-3-Clause' not in item.get('license', '') or 'GPLv2' not in item.get('license', ''):
            errors.append('Lizard FSE/HUF dual license missing: ' + rel)
        for needle in (rel, item.get('sha256', ''), 'Yann Collet, Facebook, Inc.'):
            if needle not in notice_text:
                errors.append('NOTICE missing Lizard FSE/HUF attribution: ' + needle)
    other_lz = lz.get('otherLizardBsd2Files', [])
    expected_other = [
        'NanaZip.ZS.Codecs/Lizard/lizard_compress.c',
        'NanaZip.ZS.Codecs/Lizard/lizard_decompress.c',
        'NanaZip.ZS.Codecs/Lizard/lizard_frame.c',
    ]
    if sorted(other_lz) != sorted(expected_other):
        errors.append('Lizard BSD-2 file list mismatch: %r' % other_lz)
    lt = lz.get('licenseText', {})
    if lt.get('sha256') != '7055266497633c9025b777c78eb7235af13922117480ed5c674677adc381c9d8' or lt.get('bytes') != 1549:
        errors.append('Lizard FSE/HUF BSD-3 license text identity mismatch')
    if lt.get('bundleNotice') != 'native/licenses/texts/Lizard-FSE-HUF-NOTICE.txt' or lt.get('bundleFile') != 'native/licenses/texts/Zstandard-v1.6.0-LICENSE.txt':
        errors.append('Lizard FSE/HUF bundle path mismatch')
    if lt.get('generatedSource') != 'task-115/native/licenses/texts' or 'not read or verified by task-100' not in lt.get('bundleStatus', ''):
        errors.append('Lizard FSE/HUF task-115 bundle provenance/status mismatch')
    if '2.2.0' not in lz.get('upstreamVersion', ''):
        errors.append('Lizard upstreamVersion 2.2.0 missing')
    note = lz.get('upstreamLicenseNote', '')
    for needle in ('no LICENSE or COPYING', 'not claimed to be a Lizard-vendored LICENSE', 'Yann Collet/Facebook'):
        if needle not in note:
            errors.append('Lizard FSE/HUF upstreamLicenseNote missing: ' + needle)
    for needle in ('not uniformly BSD-2-Clause', 'not claimed to be a Lizard-vendored LICENSE', '7055266497633c9025b777c78eb7235af13922117480ed5c674677adc381c9d8', 'lizard_entropy_common.c', 'native/licenses/texts/Lizard-FSE-HUF-NOTICE.txt', '2.2.0', 'does not read or verify those task-115', 'does not claim those three files are the', 'complete distribution compliance set'):
        if needle not in notice_text:
            errors.append('NOTICE missing Lizard FSE/HUF limitation: ' + needle)
    zs_tp = zs.get('thirdParty', [])
    lz_tp = [x for x in zs_tp if 'Lizard' in x.get('component', '')]
    if len(lz_tp) != 2:
        errors.append('ZS thirdParty must split Lizard into exactly 2 entries, got %d' % len(lz_tp))
    if not any('BSD-2-Clause' in x.get('license', '') and 'lizard_compress.c' in x.get('component', '') for x in lz_tp):
        errors.append('ZS thirdParty missing BSD-2 Lizard-specific entry')
    if not any('BSD-3-Clause OR GPLv2' in x.get('license', '') and 'FSE/HUF' in x.get('component', '') for x in lz_tp):
        errors.append('ZS thirdParty missing FSE/HUF BSD-3/GPLv2 entry')
    if not notice_text:
        errors.append('shipped NOTICE.md missing')
    k7 = codecs.get('k7BaseHash', {})
    if k7.get('algorithms') != ['MD2', 'MD4', 'MD5', 'SHA1', 'SHA256', 'SHA384', 'SHA512']:
        errors.append('K7BaseHash algorithm list mismatch')
    k7p = os.path.join(args.codecs_port, k7.get('source', ''))
    if not os.path.isfile(k7p) or sha_file(k7p) != k7.get('sha256'):
        errors.append('K7BaseHash source hash mismatch')

    hr_path = os.path.abspath(args.hasher_report)
    fr_path = os.path.abspath(args.format_report)
    hr = json.load(open(hr_path, encoding='utf-8'))
    fr = json.load(open(fr_path, encoding='utf-8'))
    hr_errors = hr.get('errors')
    if isinstance(hr_errors, list):
        hr_errors = len(hr_errors)
    if (hr.get('hashers'), hr.get('oracle_checks'), hr.get('known_vector_checks'), hr_errors) != (30, 630, 67, 0):
        errors.append('hasher report counts/errors mismatch')
    vv = k7.get('verifiedVectors', {})
    if (vv.get('hashers'), vv.get('oracleChecks'), vv.get('knownVectorChecks'), vv.get('errors')) != (30, 630, 67, 0):
        errors.append('K7BaseHash verifiedVectors counts mismatch')
    if vv.get('reportSha256') != sha_file(hr_path):
        errors.append('K7BaseHash reportSha256 mismatch')
    fs = fr.get('summary', {})
    if (fs.get('verifiedFixtureEntries'), fs.get('verifiedHandlerFamilies'),
            fs.get('malformedCases'), fs.get('traversalCases'), fs.get('errors')) != (17, 15, 35, 4, 0):
        errors.append('format report summary mismatch: %r' % fs)
    fv = codecs.get('formatVerification', {})
    if (fv.get('verifiedFixtureEntries'), fv.get('verifiedHandlerFamilies'),
            fv.get('malformedCases'), fv.get('traversalCases'), fv.get('errors')) != (17, 15, 35, 4, 0):
        errors.append('formatVerification counts mismatch')
    if fv.get('reportSha256') != sha_file(fr_path):
        errors.append('formatVerification reportSha256 mismatch')

    reg = codecs.get('registration', {})
    if reg.get('formatsFinalTarget') != 18 or reg.get('formatsEnabled') != 15:
        errors.append('registration target/enabled 18/15 mismatch')
    notyet = reg.get('formatsNotYet', [])
    if len(notyet) != 3:
        errors.append('registration must have exactly three not-yet formats')
    notyet_by_name = {x.get('name'): x.get('reason', '') for x in notyet}
    for name in ('Windows Overlay Filter', 'Windows Storage Spaces'):
        reason = notyet_by_name.get(name, '')
        if 'fixture-unverified' not in reason:
            errors.append('missing fixture-unverified reason for ' + name)
    sxs = notyet_by_name.get('Windows Side-by-Side (SxS)', '')
    if 'compressapi' not in sxs or 'msdelta' not in sxs:
        errors.append('SxS notyetReason incomplete')
    if reg.get('hashersEnabled') != 30 or reg.get('hashersFinalTarget') != 30:
        errors.append('hasher registration 30 mismatch')
    enabled = reg.get('enabled', [])
    if len(enabled) != 15 or len(set(enabled)) != 15:
        errors.append('registration enabled list must have 15 unique names')
    for name in enabled:
        if name in notyet_by_name:
            errors.append('format both enabled and not-yet: ' + name)
    if 'NanaZip.Codecs' in d.get('flags', {}).get('notBuilt', []):
        errors.append('flags.notBuilt still lists NanaZip.Codecs')
    cflags = d.get('flags', {}).get('codecs', {})
    if cflags.get('registration') != 'production':
        errors.append('flags.codecs.registration must be production')

    def check_production_caps(caps, label):
        local = []
        if len(caps.get('formats', [])) != 82:
            local.append('%s formats count %d != 82' % (label, len(caps.get('formats', []))))
        if len(caps.get('codecs', [])) != 36:
            local.append('%s codecs count %d != 36' % (label, len(caps.get('codecs', []))))
        if len(caps.get('hashers', [])) != 47:
            local.append('%s hashers count %d != 47' % (label, len(caps.get('hashers', []))))
        names = {f['name'] for f in caps.get('formats', [])}
        for name in enabled:
            if name not in names:
                local.append('%s missing enabled format: %s' % (label, name))
        for name in notyet_by_name:
            if name in names:
                local.append('%s not-yet format registered: %s' % (label, name))
        for name in ['Windows Side-by-Side (SxS)']:
            if name in names:
                local.append('%s Windows-only format registered: %s' % (label, name))
        return local

    caps = json.load(open(args.caps, encoding='utf-8'))
    errors.extend(check_production_caps(caps, 'live'))
    manifest_caps = d.get('capabilities', {})
    for key in ('formats', 'codecs', 'hashers'):
        if len(manifest_caps.get(key, [])) != len(caps.get(key, [])):
            errors.append('manifest capability count differs: ' + key)
        if sorted((x.get('name'), x.get('digestSize')) for x in manifest_caps.get(key, [])) != sorted((x.get('name'), x.get('digestSize')) for x in caps.get(key, [])):
            errors.append('manifest capability records differ: ' + key)

    hp = codecs.get('hasherProviders', {})
    live_rows = [(h['name'], h['digestSize']) for h in caps.get('hashers', [])]
    if hp.get('rawProviderCount') != 47 or hp.get('uniqueAlgorithmNameCount') != 47:
        errors.append('hasherProviders raw/unique counts mismatch')
    if hp.get('coreProviderCount') != 17 or hp.get('codecsProviderCount') != 30:
        errors.append('hasherProviders core/codecs split mismatch')
    if hp.get('duplicateNames') != [] or hp.get('duplicateNameSizePairs') != []:
        errors.append('hasherProviders reports duplicate names/sizes')
    if sorted((p.get('name'), p.get('digestSize')) for p in hp.get('providers', [])) != sorted(live_rows):
        errors.append('hasherProviders.providers differs from live caps')
    if len(hp.get('providers', [])) != 47:
        errors.append('hasherProviders.providers length != 47')
    if 'not 47 independent algorithm families' not in hp.get('projectionNote', ''):
        errors.append('hasherProviders projection note missing disclaim')

    mm = {}
    for k in ('core', 'zsCodecs', 'codecs'):
        m = mods[k]
        mm[k] = {'artifactSha256': sha_file(os.path.join(eng, m['artifact'])),
                 'sourceTreeSha256': m['sourceTreeSha256']}
    want = sha_bytes(json.dumps(mm, sort_keys=True, separators=(',', ':')).encode())
    if d.get('multiModuleHash') != want:
        errors.append('multiModuleHash mismatch: manifest %s != computed %s' %
                      (d.get('multiModuleHash'), want))

    exp_summary = None
    if args.experimental_caps:
        ec = json.load(open(args.experimental_caps, encoding='utf-8'))
        if len(ec.get('formats', [])) != 84 or len(ec.get('codecs', [])) != 36 or len(ec.get('hashers', [])) != 47:
            errors.append('experimental caps counts mismatch (expected 84/36/47)')
        enames = {f['name'] for f in ec.get('formats', [])}
        for name in ('Windows Overlay Filter', 'Windows Storage Spaces'):
            if name not in enames:
                errors.append('experimental caps missing ' + name)
        if 'Windows Side-by-Side (SxS)' in enames:
            errors.append('experimental caps must keep SxS excluded')
        exp_summary = {'formats': len(ec.get('formats', [])), 'codecs': len(ec.get('codecs', [])),
                       'hashers': len(ec.get('hashers', [])),
                       'gateExcluded': ['Windows Side-by-Side (SxS)'],
                       'unverifiedIncluded': ['Windows Overlay Filter', 'Windows Storage Spaces']}

    out = {
        'manifest': args.manifest,
        'multiModuleHash': want,
        'modules': mm,
        'codecsSourceTreeSha256': codecs.get('sourceTreeSha256'),
        'k7BaseHash': {'algorithms': k7.get('algorithms'), 'sha256': k7.get('sha256'),
                       'verifiedVectors': vv},
        'registration': reg,
        'hasherProviders': {k: hp.get(k) for k in ('rawProviderCount', 'uniqueAlgorithmNameCount',
                                                    'coreProviderCount', 'codecsProviderCount',
                                                    'duplicateNames', 'duplicateNameSizePairs')},
        'formatVerification': fv,
        'lizardFseHuf': {
            'selectedLicense': lz.get('selectedLicense'),
            'files': [x.get('file') for x in lz_files],
            'otherLizardBsd2Files': other_lz,
            'upstreamVersion': lz.get('upstreamVersion'),
            'licenseText': lt,
        },
        'capabilities': {k: len(v) for k, v in caps.items()},
        'experimentalCaps': exp_summary,
        'errors': errors,
    }
    if args.json_out:
        json.dump(out, open(args.json_out, 'w', encoding='utf-8'), indent=1)
    print(json.dumps({'multiModuleHash': want, 'errors': len(errors)}))
    for e in errors:
        print('ERROR:', e)
    return 1 if errors else 0


if __name__ == '__main__':
    sys.exit(main())
