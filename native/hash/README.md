# Native hash vectors (Core 17)

`vectors.json` holds independent expected digests for the 17 hashers reported by
the current pinned `NanaZip.Core` runtime. The engine worker resolves these
hashers dynamically from the loaded modules' `IHashers`; the vectors are evidence
only and are never used as a runtime lookup table.

Inputs:

- `abc`: the 3 bytes `abc`.
- `empty`: zero bytes.
- `large`: `bytes(range(256)) * 4096 + bytes(range(17))` (1,048,593 bytes), so
  streaming and chunk boundaries are exercised.

Oracle derivation (macOS arm64, 2026-12-28):

- `7zz` 26.06 (`7zz h -scrc<ALG> <file>`): BLAKE2sp, CRC32, CRC64, SHA1,
  SHA256, SHA384, SHA512, SHA3-256.
- Python 3.14 `hashlib` (independent implementation): SHA3-224, SHA3-384,
  SHA3-512, SHA512-224 (`sha512_224`), SHA512-256 (`sha512_256`), and SHAKE
  outputs (SHAKE128 = 16 bytes, SHAKE256 = 32 bytes, SHAKE128-256 = 32 bytes,
  SHAKE256-512 = 64 bytes).

Display form follows NanaZip's `HashHexToString`: digests of at most 8 bytes
are uppercase with the raw bytes reversed (CRC32/CRC64); larger digests are
lowercase in original byte order. The vector file stores the display form
produced by `7zz`/Python accordingly (SHAKE and SHA3 are lowercase; CRC32/CRC64
are uppercase).

`go test ./internal/enginehost -run TestRealHashCore17Vectors` reads this file and
checks all 51 vectors through the real worker (`MYGOZIP_WORKER_BIN` must point
at a build containing the hash API).

## Windows COM probe (Wine simulation)

`wine_hash_probe.py` drives a Windows `engine-worker.exe` under a private Wine
prefix and checks the same 51 vectors through the real `IHashers`/`IHasher` COM
interfaces, plus unknown-algorithm rejection and a recursive walk. It is a
simulation only: it does not prove native Windows or MSVC behaviour.

Example (paths are project-private `tmp/` artefacts):

```sh
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o tmp/native-hash-checksum-core/engine-worker-hash-amd64.exe ./native/worker
WINEPREFIX=$PWD/tmp/native-hash-checksum-core/wine-hash WINEARCH=win64 wineboot -u
python3 native/hash/wine_hash_probe.py \
  --worker tmp/native-hash-checksum-core/engine-worker-hash-amd64.exe \
  --module tmp/windows-safe-write/source-built \
  --wine-prefix tmp/native-hash-checksum-core/wine-hash \
  --vectors native/hash/vectors.json
```
