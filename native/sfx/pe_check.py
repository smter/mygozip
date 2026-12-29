#!/usr/bin/env python3
# Inspect a PE32+ template for the SFX host: machine, subsystem, image end,
# overlay, certificate table and import DLL names. Exit 1 on any requested
# constraint violation. Pure stdlib; never executes the file.
import argparse
import json
import struct
import sys


def u16(b, o):
    return struct.unpack_from('<H', b, o)[0]


def u32(b, o):
    return struct.unpack_from('<I', b, o)[0]


def parse_pe(data):
    if len(data) < 0x40 or data[:2] != b'MZ':
        raise ValueError('missing MZ signature')
    pe = u32(data, 0x3c)
    if pe + 24 > len(data) or data[pe:pe + 4] != b'PE\x00\x00':
        raise ValueError('missing PE signature')
    machine = u16(data, pe + 4)
    nsec = u16(data, pe + 6)
    opt_size = u16(data, pe + 20)
    chars = u16(data, pe + 22)
    opt = pe + 24
    if opt + opt_size > len(data):
        raise ValueError('optional header out of bounds')
    magic = u16(data, opt)
    if magic != 0x20b:
        raise ValueError('not PE32+')
    subsystem = u16(data, opt + 68)
    size_of_headers = u32(data, opt + 60)
    num_dirs = u32(data, opt + 108)
    if num_dirs < 5:
        raise ValueError('missing security directory')
    cert_off = u32(data, opt + 144)
    cert_size = u32(data, opt + 148)
    imp_rva = u32(data, opt + 120)
    imp_size = u32(data, opt + 124)
    sec_table = opt + opt_size
    if sec_table + nsec * 40 > len(data):
        raise ValueError('section table out of bounds')
    sections = []
    image_end = size_of_headers
    for i in range(nsec):
        sh = sec_table + i * 40
        vsize = u32(data, sh + 8)
        vaddr = u32(data, sh + 12)
        raw_size = u32(data, sh + 16)
        raw_ptr = u32(data, sh + 20)
        sections.append((vaddr, max(vsize, raw_size), raw_ptr, raw_size))
        if raw_size and raw_ptr + raw_size > image_end:
            image_end = raw_ptr + raw_size

    def rva_to_off(rva):
        for vaddr, span, raw_ptr, raw_size in sections:
            if vaddr <= rva < vaddr + span:
                off = raw_ptr + (rva - vaddr)
                if off < raw_ptr + raw_size:
                    return off
        return None

    imports = []
    if imp_rva and imp_size:
        off = rva_to_off(imp_rva)
        if off is None:
            raise ValueError('import directory RVA does not map to a section')
        for i in range(4096):
            d = off + i * 20
            if d + 20 > len(data):
                raise ValueError('import descriptor out of bounds')
            if data[d:d + 20] == b'\x00' * 20:
                break
            name_rva = u32(data, d + 12)
            name_off = rva_to_off(name_rva)
            if name_off is None:
                raise ValueError('import name RVA does not map')
            end = data.find(b'\x00', name_off)
            if end < 0:
                raise ValueError('unterminated import name')
            imports.append(data[name_off:end].decode('ascii', 'replace'))
    return {
        'machine': machine,
        'machineName': {0x8664: 'amd64', 0xaa64: 'arm64'}.get(machine, hex(machine)),
        'characteristics': chars,
        'optionalMagic': magic,
        'subsystem': subsystem,
        'imageEnd': image_end,
        'fileSize': len(data),
        'overlayBytes': len(data) - image_end,
        'certificateOffset': cert_off,
        'certificateSize': cert_size,
        'imports': sorted(set(imports)),
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('file')
    ap.add_argument('--expect-arch', choices=['amd64', 'arm64'])
    ap.add_argument('--expect-subsystem', type=int)
    ap.add_argument('--no-overlay', action='store_true')
    ap.add_argument('--no-cert', action='store_true')
    ap.add_argument('--no-nanazip-import', action='store_true')
    args = ap.parse_args()
    with open(args.file, 'rb') as f:
        data = f.read()
    try:
        info = parse_pe(data)
    except ValueError as e:
        print(json.dumps({'error': str(e)}))
        return 1
    errors = []
    if args.expect_arch and info['machineName'] != args.expect_arch:
        errors.append('machine %s != %s' % (info['machineName'], args.expect_arch))
    if args.expect_subsystem is not None and info['subsystem'] != args.expect_subsystem:
        errors.append('subsystem %d != %d' % (info['subsystem'], args.expect_subsystem))
    if args.no_overlay and info['overlayBytes'] != 0:
        errors.append('template has %d overlay bytes' % info['overlayBytes'])
    if args.no_cert and (info['certificateOffset'] != 0 or info['certificateSize'] != 0):
        errors.append('template already has a certificate table')
    if args.no_nanazip_import:
        for name in info['imports']:
            if 'nanazip' in name.lower() or '7z' in name.lower():
                errors.append('template imports %s' % name)
    info['errors'] = errors
    print(json.dumps(info, indent=2))
    return 1 if errors else 0


if __name__ == '__main__':
    sys.exit(main())