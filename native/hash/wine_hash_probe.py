#!/usr/bin/env python3
"""Verify the Windows COM hash backend under Wine against vectors.json.

The worker must be a Windows amd64 engine-worker.exe built with
CGO_ENABLED=0 GOOS=windows GOARCH=amd64, and --module must be a validated
Windows module directory (source-built or official Core DLL). Wine is a
simulation, not real Windows; this probe exists to prove the COM vtable
calls, runtime hasher resolution and display-hex formatting are real.
"""

import argparse
import json
import os
import pathlib
import select
import struct
import subprocess
import sys
import tempfile
import time

CORE = [
    "BLAKE2sp", "CRC32", "CRC64", "SHA1", "SHA256", "SHA3-224", "SHA3-256",
    "SHA3-384", "SHA3-512", "SHAKE128", "SHAKE256", "SHAKE128-256",
    "SHAKE256-512", "SHA384", "SHA512", "SHA512-224", "SHA512-256",
]


def read_exact(fd, n, timeout=120.0):
    buf = b""
    deadline = time.time() + timeout
    while len(buf) < n:
        left = deadline - time.time()
        if left <= 0:
            raise TimeoutError("read timeout")
        ready, _, _ = select.select([fd], [], [], left)
        if not ready:
            raise TimeoutError("read timeout")
        chunk = os.read(fd, n - len(buf))
        if not chunk:
            raise EOFError("worker stdout closed")
        buf += chunk
    return buf


class Worker:
    def __init__(self, wine, exe, module, env, cwd):
        self.proc = subprocess.Popen(
            [wine, exe, "--module-dir", module],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            env=env, cwd=cwd,
        )
        self.fd = self.proc.stdout.fileno()

    def send(self, obj):
        payload = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()
        self.proc.stdin.write(struct.pack(">I", len(payload)) + payload)
        self.proc.stdin.flush()

    def recv(self, timeout=120.0):
        n = struct.unpack(">I", read_exact(self.fd, 4, timeout))[0]
        return json.loads(read_exact(self.fd, n, timeout))

    def request(self, obj):
        self.send(obj)
        while True:
            msg = self.recv()
            if msg.get("type") != "progress":
                return msg

    def close(self):
        self.proc.stdin.close()
        try:
            rc = self.proc.wait(timeout=20)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            rc = self.proc.wait()
        err = self.proc.stderr.read().decode(errors="replace")
        return rc, err


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--worker", required=True, help="host path to Windows engine-worker.exe")
    ap.add_argument("--module", required=True, help="host path to validated Windows module dir")
    ap.add_argument("--wine-prefix", required=True)
    ap.add_argument("--vectors", required=True, help="path to native/hash/vectors.json")
    ap.add_argument("--wine", default=os.environ.get("WINE_BIN", "wine"))
    args = ap.parse_args()

    env = dict(os.environ, WINEPREFIX=os.path.abspath(args.wine_prefix), WINEARCH="win64", WINEDEBUG="-all")
    os.environ.update(env)
    worker = os.path.abspath(args.worker)
    module = os.path.abspath(args.module)
    if not os.path.isfile(worker) or not os.path.isdir(module):
        print("worker or module path is missing", file=sys.stderr)
        return 2

    def wpath(p):
        return subprocess.check_output(["winepath", "-w", str(p)], env=env).decode().strip()

    work = pathlib.Path(tempfile.mkdtemp(prefix="wine-hash-", dir=os.path.dirname(worker)))
    (work / "abc.bin").write_bytes(b"abc")
    (work / "empty.bin").write_bytes(b"")
    large = bytes(range(256)) * 4096 + bytes(range(17))
    (work / "large.bin").write_bytes(large)
    tree = work / "tree"
    (tree / "sub").mkdir(parents=True)
    (tree / "a.txt").write_text("A")
    (tree / "sub" / "b.txt").write_text("B")

    vectors = json.loads(pathlib.Path(args.vectors).read_text())
    w = Worker(args.wine, wpath(worker), wpath(module), env, str(work))
    try:
        w.send({"type": "hello", "protocol": 1, "client": "wine-hash-probe"})
        ack = w.recv()
        if ack.get("type") != "helloAck":
            print("hello failed:", ack)
            return 1
        hashers = ack["capabilities"].get("hashers") or []
        live = {h["name"]: h["digestSize"] for h in hashers}
        missing = [name for name in CORE if name not in live]
        if missing:
            print("missing core hashers:", missing)
            return 1

        inputs = [wpath(work / (label + ".bin")) for label in ("abc", "empty", "large")]
        names = [name for name in CORE if name in live]
        got = w.request({"type": "hash", "id": 1, "inputs": inputs, "algorithms": names})
        if got.get("type") != "done" or got.get("status") != "ok" or got.get("hashFailures"):
            print("hash request failed:", got)
            return 1
        by_path = {}
        for f in got.get("hashes") or []:
            by_path[f["path"]] = {d["algorithm"]: d["hex"] for d in f["digests"]}
        bad = 0
        for label, inp in zip(("abc", "empty", "large"), inputs):
            result = by_path.get(inp)
            if result is None:
                print("missing result for", label)
                bad += 1
                continue
            for alg in names:
                want = vectors[label].get(alg)
                if want is not None and result.get(alg) != want:
                    print("MISMATCH", label, alg, result.get(alg), "want", want)
                    bad += 1
        if bad:
            return 1

        err = w.request({"type": "hash", "id": 2, "inputs": [inputs[0]], "algorithms": ["NO-SUCH-ALG"]})
        if err.get("type") != "error" or err.get("code") != "unsupported":
            print("unknown algorithm was not rejected:", err)
            return 1

        tree_win = wpath(tree)
        rec = w.request({"type": "hash", "id": 3, "inputs": [tree_win], "algorithms": ["SHA256"], "recursive": True})
        if rec.get("type") != "done" or rec.get("status") != "ok" or len(rec.get("hashes") or []) != 2 or rec.get("hashFailures"):
            print("recursive hash failed:", rec)
            return 1
        expected = {
            "a.txt": "559aead08264d5795d3909718cdd05abd49572e84fe55590eef31a88a08fdffd",
            "b.txt": "df7e70e5021544f4834bbee64a9e3789febc4be81470df629cad6ddb03320a5c",
        }
        for f in rec["hashes"]:
            base = os.path.basename(f["path"].replace("\\", "/"))
            if expected.get(base) != f["digests"][0]["hex"]:
                print("recursive digest mismatch:", f)
                return 1
        print(f"WINE HASH PROBE PASS: {len(names)} hashers x 3 files, {len(names)*3} vectors; unknown rejected; recursive 2 files")
        return 0
    finally:
        rc, errout = w.close()
        if rc != 0:
            print("worker exit", rc, "stderr:", errout[:300], file=sys.stderr)
        for p in sorted(work.rglob("*")):
            if p.is_file():
                p.unlink()
        for p in sorted(work.rglob("*"), reverse=True):
            if p.is_dir():
                p.rmdir()
        work.rmdir()


if __name__ == "__main__":
    sys.exit(main())
