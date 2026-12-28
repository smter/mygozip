#!/usr/bin/env python3
"""Verify all 30 NanaZip.Codecs hashers with known vectors, independent
implementations and streaming chunk patterns.

Run with a Python that has pycryptodome, blake3 and xxhash installed:
  venv/bin/python native/codecs-port/tests/verify_hashers.py \
      --probe build/codecs-probe --module build/NanaZip.Codecs.so \
      --rhash-oracle build/rhash_oracle --work tmp/hasher-work --json-out report.json
"""

import argparse
import hashlib
import json
import os
import subprocess
import sys

from Crypto.Hash import MD2, MD4, MD5, RIPEMD160
import blake3
import xxhash

RHASH_ALGOS = {
    "AICH": "aich",
    "ED2K": "ed2k",
    "EDON-R-224": "edonr224",
    "EDON-R-256": "edonr256",
    "EDON-R-384": "edonr384",
    "EDON-R-512": "edonr512",
    "GOST94": "gost94",
    "GOST94CryptoPro": "gost94cryptopro",
    "GOST12-256": "gost12-256",
    "GOST12-512": "gost12-512",
    "HAS-160": "has160",
    "SNEFRU-128": "snefru128",
    "SNEFRU-256": "snefru256",
    "TIGER": "tiger",
    "TIGER2": "tiger2",
    "TTH": "tth",
    "WHIRLPOOL": "whirlpool",
}

# 7-Zip's hasher ABI convention: digests of at most 8 bytes are emitted as
# the little-endian bytes of the numeric hash value. XXH32/XXH64/XXH3_64bits
# follow that convention; XXH3_128bits is a 16-byte canonical digest.
LE_DIGEST_HASHERS = {"XXH32", "XXH64", "XXH3_64bits"}

PYCRYPTODOME = {
    "MD2": MD2,
    "MD4": MD4,
    "MD5": MD5,
    "RIPEMD-160": RIPEMD160,
}

# RFC 1319 (MD2), RFC 1320 (MD4), RFC 1321 (MD5) test suite.
RFC_MD_VECTORS = {
    "empty": {
        "MD2": "8350e5a3e24c153df2275c9f80692773",
        "MD4": "31d6cfe0d16ae931b73c59d7e0c089c0",
        "MD5": "d41d8cd98f00b204e9800998ecf8427e",
    },
    "a": {
        "MD2": "32ec01ec4a6dac72c0ab96fb34c0b5d1",
        "MD4": "bde52cb31de33e46245e05fbdbd6fb24",
        "MD5": "0cc175b9c0f1b6a831c399e269772661",
    },
    "abc": {
        "MD2": "da853b0d3f88d99b30283a69e6ded6bb",
        "MD4": "a448017aaf21d8525fc10ae87aa6729d",
        "MD5": "900150983cd24fb0d6963f7d28e17f72",
    },
    "message digest": {
        "MD2": "ab4f496bfb2a530b219ff33031fe06b0",
        "MD4": "d9130a8164549fe818874806e1c7014b",
        "MD5": "f96b697d7cb7938d525a2f31aaf161d0",
    },
    "alpha": {
        "MD2": "4e8ddff3650292ab5a4108c3aa47940b",
        "MD4": "d79e1c308aa5bbcdeea8ed63df412da9",
        "MD5": "c3fcd3d76192e4007dfb496cca67e13b",
    },
    "alnum": {
        "MD2": "da33def2a42df13975352846c30338cd",
        "MD4": "043f8582f241db351ce627e153e7f0e4",
        "MD5": "d174ab98d277d9f5a5611c2c9f419d9f",
    },
    "digits": {
        "MD2": "d5976f79d83d3a0dc9806c3c66f3efd8",
        "MD4": "e33b4ddc9c38f2199c3e7b164fcc0536",
        "MD5": "57edf4a22be3c955ac49da2e2107b67a",
    },
}

# Well-known published vectors for the remaining algorithms.
KNOWN_VECTORS = {
    ("BLAKE3", "abc"): "6437b3ac38465133ffb63b75273a8db548c558465d79db03fd359c6cd5bd9d85",
    ("BLAKE3", "empty"): "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262",
    ("BLAKE2b", "abc"): "ba80a53f981c4d0d6a2797b69f12f6e94c212f14685ac4b74b12bb6fdbffa2d17d87c5392aab792dc252d5de4533cc9518d38aa8dbf1925ab92386edd4009923",
    ("BLAKE2b", "empty"): "786a02f742015903c6c6fd852552d272912f4740e15847618a86e217f71f5419d25e1031afee585313896444934eb04b903a685b1448b755d56f701afe9be2ce",
    ("SM3", "abc"): "66c7f0f462eeedd9d1f2d46bdc10e4e24167c4875cf2f7a2297da02b8f4ba8e0",
    ("SM3", "empty"): "1ab21d8355cfa17f8e61194831e81a8f22bec8c728fefb747ed035eb5082aa2b",
    ("RIPEMD-160", "empty"): "9c1185a5c5e9fc54612808977ee8f548b2258d31",
    ("RIPEMD-160", "a"): "0bdc9d2d256b3ee9daae347be6f4dc835a467ffe",
    ("RIPEMD-160", "abc"): "8eb208f7e05d987a9b044a8e98c6b087f15a0bfc",
    ("WHIRLPOOL", "abc"): "4e2448a4c6f486bb16b6562c73b4020bf3043e3a731bce721ae1b303d97e6d4c7181eebdb6c57e277d0e34957114cbd6c797fc9d95d8b582d225292076d4eef5",
    ("WHIRLPOOL", "empty"): "19fa61d75522a4669b44e39c1d2e1726c530232130d407f89afee0964997f7a73e83be698b288febcf88e3e03c4f0757ea8964e59b63d93708b138cc42a66eb3",
    ("TIGER", "empty"): "3293ac630c13f0245f92bbb1766e16167a4e58492dde73f3",
    ("TIGER", "abc"): "2aab1484e8c158f2bfb8c5ff41b57a525129131c957b5f93",
    ("ED2K", "abc"): "a448017aaf21d8525fc10ae87aa6729d",
    ("AICH", "abc"): "a9993e364706816aba3e25717850c26c9cd0d89d",
    ("XXH32", "empty"): "02cc5d05",
    ("XXH64", "empty"): "ef46db3751d8e999",
    ("XXH3_64bits", "empty"): "2d06800538d394c2",
    ("XXH3_128bits", "empty"): "99aa06d3014798d86001c324468d497f",
}

INPUTS = {
    "empty": b"",
    "a": b"a",
    "abc": b"abc",
    "message digest": b"message digest",
    "alpha": b"abcdefghijklmnopqrstuvwxyz",
    "alnum": b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
    "digits": b"1234567890" * 8,
    "medium": bytes((i * 131 + 17) & 0xFF for i in range(4096 + 333)),
    "long": bytes((i * 131 + 17) & 0xFF for i in range(1048576 + 333)),
}

CHUNKS = {
    "empty": [0],
    "a": [0, 1],
    "abc": [0, 1],
    "message digest": [0, 7],
    "alpha": [0, 1],
    "alnum": [0, 1],
    "digits": [0, 7],
    "medium": [0, 1, 7, 64, 4096],
    "long": [0, 4096, 65537],
}


def stream_cryptodome(module, data, chunk):
    h = module.new()
    if chunk <= 0 or chunk >= len(data):
        h.update(data)
    else:
        for i in range(0, len(data), chunk):
            h.update(data[i:i + chunk])
    return h.hexdigest()


def stream_hashlib(name, data, chunk):
    h = hashlib.new(name)
    if chunk <= 0 or chunk >= len(data):
        h.update(data)
    else:
        for i in range(0, len(data), chunk):
            h.update(data[i:i + chunk])
    return h.hexdigest()


def stream_xxh(factory, data, chunk):
    h = factory()
    if chunk <= 0 or chunk >= len(data):
        h.update(data)
    else:
        for i in range(0, len(data), chunk):
            h.update(data[i:i + chunk])
    return h.hexdigest()


def stream_blake3(data, chunk):
    h = blake3.blake3()
    if chunk <= 0 or chunk >= len(data):
        h.update(data)
    else:
        for i in range(0, len(data), chunk):
            h.update(data[i:i + chunk])
    return h.hexdigest()


def btih_oracle(data):
    """Independent Python implementation of NanaZip's BTIH hasher semantics:
    fixed 16 KiB pieces, SHA-1 per piece, then SHA-1 of the BEP-3 info dict
    without name/length fields."""
    pieces = b""
    for i in range(0, len(data), 16384):
        pieces += hashlib.sha1(data[i:i + 16384]).digest()
    info = (b"d12:piece lengthi16384e6:pieces" +
            str(len(pieces)).encode() + b":" + pieces + b"e")
    return hashlib.sha1(info).hexdigest()


def oracle_digest(hasher, name, path, data, chunk, rhash_oracle):
    if hasher in RHASH_ALGOS:
        out = subprocess.check_output(
            [rhash_oracle, RHASH_ALGOS[hasher], path, str(chunk)])
        return out.decode().strip()
    if hasher in PYCRYPTODOME:
        return stream_cryptodome(PYCRYPTODOME[hasher], data, chunk)
    if hasher == "SM3":
        return stream_hashlib("sm3", data, chunk)
    if hasher == "SHA224":
        return stream_hashlib("sha224", data, chunk)
    if hasher == "BLAKE2b":
        return stream_hashlib("blake2b", data, chunk)
    if hasher == "BLAKE3":
        return stream_blake3(data, chunk)
    if hasher == "XXH32":
        return stream_xxh(lambda: xxhash.xxh32(), data, chunk)
    if hasher == "XXH64":
        return stream_xxh(lambda: xxhash.xxh64(), data, chunk)
    if hasher == "XXH3_64bits":
        return stream_xxh(lambda: xxhash.xxh3_64(), data, chunk)
    if hasher == "XXH3_128bits":
        return stream_xxh(lambda: xxhash.xxh3_128(), data, chunk)
    if hasher == "BTIH":
        return btih_oracle(data)
    raise KeyError(hasher)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--probe", required=True)
    ap.add_argument("--module", required=True)
    ap.add_argument("--rhash-oracle", required=True)
    ap.add_argument("--work", required=True)
    ap.add_argument("--json-out", default="")
    args = ap.parse_args()
    os.makedirs(args.work, exist_ok=True)

    paths = {}
    for name, data in INPUTS.items():
        p = os.path.join(args.work, name + ".bin")
        with open(p, "wb") as f:
            f.write(data)
        paths[name] = p

    caps = json.loads(subprocess.check_output(
        [args.probe, "caps", "--module", args.module]))
    hashers = sorted(h["name"] for h in caps["hashers"])
    expected_30 = sorted([
        "MD2", "MD4", "MD5", "BLAKE3", "SM3", "AICH", "BLAKE2b", "ED2K",
        "EDON-R-224", "EDON-R-256", "EDON-R-384", "EDON-R-512", "GOST94",
        "GOST94CryptoPro", "GOST12-256", "GOST12-512", "HAS-160",
        "RIPEMD-160", "SHA224", "SNEFRU-128", "SNEFRU-256", "TIGER",
        "TIGER2", "BTIH", "TTH", "WHIRLPOOL", "XXH32", "XXH64",
        "XXH3_64bits", "XXH3_128bits",
    ])
    errors = []
    if hashers != expected_30:
        errors.append("hasher set differs: %r" % hashers)

    checks = 0
    known_checks = 0
    vector_rows = []
    for input_name, chunks in CHUNKS.items():
        path = paths[input_name]
        data = INPUTS[input_name]
        for chunk in chunks:
            got = json.loads(subprocess.check_output(
                [args.probe, "hash", "--module", args.module,
                 "--input", path, "--chunk", str(chunk)]))
            got_by_name = {row["name"]: row["hex"] for row in got}
            if sorted(got_by_name) != expected_30:
                errors.append("chunk %s/%d returned hashers %r" %
                              (input_name, chunk, sorted(got_by_name)))
            for h in expected_30:
                exp = oracle_digest(h, input_name, path, data, chunk,
                                    args.rhash_oracle)
                if h in LE_DIGEST_HASHERS:
                    exp = bytes.fromhex(exp)[::-1].hex()
                checks += 1
                if got_by_name.get(h) != exp:
                    errors.append("MISMATCH %s input=%s chunk=%d got=%s exp=%s" %
                                  (h, input_name, chunk, got_by_name.get(h), exp))
                kv = KNOWN_VECTORS.get((h, input_name))
                if kv is None and input_name in RFC_MD_VECTORS:
                    kv = RFC_MD_VECTORS[input_name].get(h)
                if kv is not None:
                    known_checks += 1
                    if h in LE_DIGEST_HASHERS:
                        kv = bytes.fromhex(kv)[::-1].hex()
                    if got_by_name.get(h) != kv:
                        errors.append("KNOWN VECTOR MISMATCH %s input=%s got=%s known=%s" %
                                      (h, input_name, got_by_name.get(h), kv))
                    if exp != kv:
                        errors.append("ORACLE vs KNOWN DIFF %s input=%s oracle=%s known=%s" %
                                      (h, input_name, exp, kv))
        vector_rows.append({
            "input": input_name,
            "bytes": len(data),
            "chunks": chunks,
            "hashers": len(expected_30),
        })

    report = {
        "module": args.module,
        "hashers": len(hashers),
        "oracle_checks": checks,
        "known_vector_checks": known_checks,
        "inputs": vector_rows,
        "errors": errors,
    }
    if args.json_out:
        with open(args.json_out, "w") as f:
            json.dump(report, f, indent=2)
            f.write("\n")
    print(json.dumps({k: report[k] for k in
                      ("hashers", "oracle_checks", "known_vector_checks",
                       "errors") if k != "errors"}, indent=2))
    if errors:
        print("ERRORS (%d):" % len(errors), file=sys.stderr)
        for e in errors[:40]:
            print("  " + e, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
