#!/usr/bin/env bash
# Builds the pure-Go Windows worker and verifies the pinned Core adapters under
# a private Wine 11 prefix. It exercises hello/capabilities/inspect/test, compares
# 7z/zip items with the 7zz oracle, answers and cancels password prompts, checks
# read-only fail-closed extract/create, validates approved staged extraction and
# new 7z/zip creation through an inherited stage handle, tests cancellation and
# kill cleanup, rejects tampered read-only/read-write manifests, and compiles
# ARM64 without executing it. It never installs the MSIX or touches ~/.wine.
set -euo pipefail

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)

set +u
WORK="$MYGOZIP_WINCOM_WORK"
ORACLE="$MYGOZIP_ORACLE_7ZZ"
WINE_BIN="$WINE_BIN"
set -u
if [ -z "$WORK" ]; then WORK="$ROOT/tmp/windows-safe-write"; fi
if [ -z "$ORACLE" ]; then ORACLE=/opt/homebrew/bin/7zz; fi
if [ -z "$WINE_BIN" ]; then WINE_BIN=wine; fi
if ! command -v "$WINE_BIN" >/dev/null 2>&1; then
  echo "wine not found: $WINE_BIN" >&2
  exit 2
fi
if [ ! -x "$ORACLE" ]; then
  echo "7zz oracle not executable: $ORACLE" >&2
  exit 2
fi

BUILD="$WORK/build"
LOGS="$WORK/logs"
FIX="$WORK/fixtures"
PREFIX="$WORK/wine"
mkdir -p "$BUILD" "$LOGS" "$FIX" "$PREFIX"
export MYGOZIP_WINCOM_WORK="$WORK"
export WINEPREFIX="$PREFIX" WINEARCH=win64 WINEDEBUG=-all MVK_CONFIG_LOG_LEVEL=0
export GOWORK=off
export WINE_BIN

PASS=win-pass-123
WRONG=wrong-pass-456
UNI_PASS='7z-密碼-🔐-Q"uote\Back'
ZIP_PASS=winzip-pass-123

echo "== fetch fixed Windows assets =="
if ! bash "$NATIVE/scripts/fetch-windows-core.sh" > "$LOGS/fetch.log" 2>&1; then
  echo "FAILED: fetch-windows-core.sh" >&2
  tail -30 "$LOGS/fetch.log" >&2
  exit 1
fi
tail -4 "$LOGS/fetch.log"

echo "== write pinned build manifests (read-only regression + read-write builds) =="
node "$NATIVE/scripts/write-windows-manifest.mjs" --module "$WORK/source-built" --origin source-built-amd64 --adapter-mode readOnly > "$LOGS/manifest-source.log" 2>&1
node "$NATIVE/scripts/write-windows-manifest.mjs" --module "$WORK/official/x64" --origin official-msix-amd64 --adapter-mode readOnly > "$LOGS/manifest-official-amd64.log" 2>&1
# ARM64 is compile/static only; keep its manifest conservative read-only.
node "$NATIVE/scripts/write-windows-manifest.mjs" --module "$WORK/official/arm64" --origin official-msix-arm64 --adapter-mode readOnly > "$LOGS/manifest-official-arm64.log" 2>&1
cat "$LOGS/manifest-source.log" "$LOGS/manifest-official-amd64.log" "$LOGS/manifest-official-arm64.log"

WRITE_MODULES="$WORK/write-modules"
rm -rf "$WRITE_MODULES"
mkdir -p "$WRITE_MODULES"
cp -R "$WORK/source-built" "$WRITE_MODULES/source-built"
cp -R "$WORK/official/x64" "$WRITE_MODULES/official-amd64"
node "$NATIVE/scripts/write-windows-manifest.mjs" --module "$WRITE_MODULES/source-built" --origin source-built-amd64 --adapter-mode readWrite > "$LOGS/manifest-write-source.log" 2>&1
node "$NATIVE/scripts/write-windows-manifest.mjs" --module "$WRITE_MODULES/official-amd64" --origin official-msix-amd64 --adapter-mode readWrite > "$LOGS/manifest-write-official-amd64.log" 2>&1
cat "$LOGS/manifest-write-source.log" "$LOGS/manifest-write-official-amd64.log"

echo "== build Windows worker (CGO_ENABLED=0) =="
if ! (cd "$NATIVE/worker" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o "$BUILD/engine-worker-amd64.exe" .) > "$LOGS/build-amd64.log" 2>&1; then
  echo "FAILED: amd64 build" >&2
  tail -40 "$LOGS/build-amd64.log" >&2
  exit 1
fi
if ! (cd "$NATIVE/worker" && CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -o "$BUILD/engine-worker-arm64.exe" .) > "$LOGS/build-arm64.log" 2>&1; then
  echo "FAILED: arm64 build" >&2
  tail -40 "$LOGS/build-arm64.log" >&2
  exit 1
fi
if ! (cd "$NATIVE/worker" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -o "$BUILD/wincom-tests-amd64.exe" .) > "$LOGS/build-tests.log" 2>&1; then
  echo "FAILED: windows test compile" >&2
  tail -40 "$LOGS/build-tests.log" >&2
  exit 1
fi
if ! (cd "$NATIVE/worker" && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet .) > "$LOGS/vet-amd64.log" 2>&1; then
  echo "FAILED: windows go vet" >&2
  tail -40 "$LOGS/vet-amd64.log" >&2
  exit 1
fi

{
  echo "utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  go version
  echo "--- amd64 worker build metadata"
  go version -m "$BUILD/engine-worker-amd64.exe" | grep -E "go1|path|CGO_ENABLED|GOARCH|GOOS"
  echo "--- arm64 worker build metadata (compile only, never executed)"
  go version -m "$BUILD/engine-worker-arm64.exe" | grep -E "go1|path|CGO_ENABLED|GOARCH|GOOS"
  echo "--- PE machines"
  file "$BUILD/engine-worker-amd64.exe" "$BUILD/engine-worker-arm64.exe"
} > "$LOGS/build-info.txt"
cat "$LOGS/build-info.txt"

echo "== create oracle fixtures =="
rm -rf "$FIX"
mkdir -p "$FIX/in/sub" "$FIX/in/empty_dir"
printf "hello mygozip\n" > "$FIX/in/hello.txt"
printf "中文内容 line 2\n" > "$FIX/in/unicode_中文.txt"
printf "nested file with more text\n" > "$FIX/in/sub/nested.txt"
printf "space name file\n" > "$FIX/in/space name.txt"
: > "$FIX/in/empty.txt"
FIX="$FIX" python3 - <<'PY'
import os, pathlib, random
fix = pathlib.Path(os.environ['FIX'])
(fix / 'in' / 'blob.bin').write_bytes(bytes((i * 37 + 11) & 0xff for i in range(8192)))
cance = fix / 'cancel-src' / 'in'
cance.mkdir(parents=True, exist_ok=True)
r = random.Random(20261228)
left = 64 * 1024 * 1024
with open(cance / 'big.bin', 'wb') as f:
    while left:
        n = min(left, 1 << 20)
        f.write(r.randbytes(n)); left -= n
sym = fix / 'symlink-src' / 'in'
sym.mkdir(parents=True, exist_ok=True)
(sym / 'hello.txt').write_text('hello symlink target\n')
(sym / 'link.txt').unlink(missing_ok=True)
(sym / 'link.txt').symlink_to('hello.txt')
PY
TZ=UTC touch -t 202612280000.00 "$FIX/in/hello.txt" "$FIX/in/unicode_中文.txt" "$FIX/in/sub/nested.txt" "$FIX/in/space name.txt" "$FIX/in/empty.txt" "$FIX/in/blob.bin"
ORACLE="$ORACLE" FIX="$FIX" PASS="$PASS" UNI_PASS="$UNI_PASS" bash -c '
  set -euo pipefail
  cd "$FIX"
  "$ORACLE" a -bso0 -m0=LZMA2 -mx=7 sample.7z in
  "$ORACLE" a -bso0 -tzip -mx=5 sample.zip in
  "$ORACLE" a -bso0 -m0=LZMA2 -mx=7 -p"$PASS" -mhe=on enc.7z in
  "$ORACLE" a -bso0 -tzip -mem=AES256 -mx=5 -p"$PASS" enc.zip in
  "$ORACLE" a -bso0 -m0=LZMA2 -mx=7 -p"$UNI_PASS" -mhe=on enc-unicode.7z in
  "$ORACLE" a -bso0 -ttar -snl symlink.tar symlink-src/in
  (cd cancel-src && "$ORACLE" a -bso0 -m0=LZMA2 -mx=1 "$FIX/cancel-copy.7z" in)
  "$ORACLE" l -slt sample.7z > sample.7z.list.txt
  "$ORACLE" l -slt sample.zip > sample.zip.list.txt
  "$ORACLE" l -slt -p"$PASS" enc.7z > enc.7z.list.txt 2>&1
  "$ORACLE" l -slt -p"$PASS" enc.zip > enc.zip.list.txt 2>&1
  head -c 100 /dev/urandom > garbage.7z
' > "$LOGS/fixtures.log" 2>&1 || {
  echo "FAILED: fixture creation" >&2
  tail -30 "$LOGS/fixtures.log" >&2
  exit 1
}
ls -l "$FIX/sample.7z" "$FIX/sample.zip" "$FIX/enc.7z" "$FIX/enc.zip" "$FIX/enc-unicode.7z" "$FIX/garbage.7z" "$FIX/symlink.tar" "$FIX/cancel-copy.7z"

echo "== private Wine prefix =="
if [ ! -d "$PREFIX/drive_c" ]; then
  if ! "$WINE_BIN" wineboot -u > "$LOGS/wineboot.log" 2>&1; then
    echo "FAILED: wineboot in private prefix" >&2
    tail -30 "$LOGS/wineboot.log" >&2
    exit 1
  fi
fi

run_go_tests() {
  local label=$1 module=$2 filter=$3 logname=$4 write_work=$5
  local modw fixw writew workerw
  modw=$(winepath -w "$module")
  fixw=$(winepath -w "$FIX")
  if [ -z "$write_work" ]; then write_work="$WORK/write-e2e/$label"; fi
  writew=$(winepath -w "$write_work")
  workerw=$(winepath -w "$BUILD/engine-worker-amd64.exe")
  mkdir -p "$write_work"
  if ! MYGOZIP_WINCOM_TEST_MODULE="$modw" MYGOZIP_WINCOM_TEST_FIXTURES="$fixw" \
      MYGOZIP_WINCOM_TEST_WRITE_WORK="$writew" MYGOZIP_WINCOM_TEST_WORKER="$workerw" \
      MYGOZIP_WINCOM_TEST_WINE_ZIP_BLOCKED=1 \
      "$WINE_BIN" "$BUILD/wincom-tests-amd64.exe" -test.v -test.run "$filter" -test.timeout 420s \
      > "$LOGS/$logname.out" 2> "$LOGS/$logname.err"; then
    echo "FAILED: Go tests $label ($logname)" >&2
    tail -80 "$LOGS/$logname.out" >&2
    tail -20 "$LOGS/$logname.err" >&2
    exit 1
  fi
  tail -3 "$LOGS/$logname.out" | sed "s/^/  [$label] /"
}

echo "== Go read regression: layout, manifest tamper, read backend, read-only write denial =="
run_go_tests source-built "$WORK/source-built" "TestWinCom(Layout|ManifestValidation|ReadBackend|ReadOnlyWritesDenied)" "go-tests-source-built" ""
run_go_tests official-amd64 "$WORK/official/x64" "TestWinCom(Layout|ManifestValidation|ReadBackend|ReadOnlyWritesDenied)" "go-tests-official-amd64" ""

echo "== Go write tests: approved output, new 7z/zip creation, unicode secret, cancel/kill, negatives =="
run_go_tests source-built "$WRITE_MODULES/source-built" "TestWinComWrite" "go-write-tests-source-built" "$WORK/write-e2e/source-built"
run_go_tests official-amd64 "$WRITE_MODULES/official-amd64" "TestWinComWrite" "go-write-tests-official-amd64" "$WORK/write-e2e/official-amd64"

echo "== protocol e2e and manifest rejection under Wine =="
if ! python3 - "$WORK" "$PASS" "$WRONG" > "$LOGS/e2e.out" 2> "$LOGS/e2e.err" <<'PY'
import json, os, select, shutil, struct, subprocess, sys, time

WORK = sys.argv[1]
PASS = sys.argv[2]
WRONG = sys.argv[3]
WINE = os.environ.get("WINE_BIN", "wine")
PREFIX = os.path.join(WORK, "wine")
EXE = os.path.join(WORK, "build", "engine-worker-amd64.exe")
FIX = os.path.join(WORK, "fixtures")
ENV = dict(os.environ, WINEPREFIX=PREFIX, WINEARCH="win64",
           WINEDEBUG="-all", MVK_CONFIG_LOG_LEVEL="0")

def wpath(p):
    return subprocess.check_output(["winepath", "-w", p], env=ENV).decode().strip()

def read_exact(fd, n, timeout=30.0):
    buf = b""
    deadline = time.time() + timeout
    while len(buf) < n:
        left = deadline - time.time()
        if left <= 0:
            raise TimeoutError("read timeout")
        r, _, _ = select.select([fd], [], [], left)
        if not r:
            raise TimeoutError("read timeout")
        chunk = os.read(fd, n - len(buf))
        if not chunk:
            raise EOFError("stdout closed")
        buf += chunk
    return buf

class Worker:
    def __init__(self, module, extra_env=None):
        env = dict(ENV)
        if extra_env:
            env.update(extra_env)
        self.proc = subprocess.Popen(
            [WINE, EXE, "--module-dir", wpath(module)],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            env=env, cwd=WORK,
        )
        self.fd = self.proc.stdout.fileno()
        self.raw = []
        self.frames = []
    def send(self, obj):
        payload = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()
        self.proc.stdin.write(struct.pack(">I", len(payload)) + payload)
        self.proc.stdin.flush()
    def recv(self, timeout=30.0):
        hdr = read_exact(self.fd, 4, timeout)
        (n,) = struct.unpack(">I", hdr)
        payload = read_exact(self.fd, n, timeout)
        self.raw.append(payload)
        obj = json.loads(payload)
        self.frames.append(obj)
        return obj
    def request(self, obj, password=None, cancel_prompt=False, timeout=60.0):
        self.send(obj)
        prompts = 0
        while True:
            m = self.recv(timeout)
            t = m.get("type")
            if t == "prompt":
                prompts += 1
                if cancel_prompt:
                    self.send({"type": "cancel"})
                elif password is None:
                    raise RuntimeError("unexpected prompt for id %r: %r" % (obj.get("id"), m))
                else:
                    self.send({"type": "answer", "promptId": m["promptId"], "value": password})
                continue
            if t in ("done", "error"):
                return m, prompts
    def close(self):
        try:
            self.proc.stdin.close()
        except Exception:
            pass
        try:
            rc = self.proc.wait(timeout=20)
        except subprocess.TimeoutExpired:
            self.proc.terminate()
            rc = self.proc.wait(timeout=10)
        err = self.proc.stderr.read()
        return rc, err

def parse_oracle(path):
    items = []
    cur = None
    for line in open(path, encoding="utf-8"):
        line = line.rstrip("\n")
        if line.startswith("Path = "):
            if cur is not None:
                items.append(cur)
            cur = {"path": line[len("Path = "):], "dir": False, "size": None,
                   "crc": "", "method": "", "encrypted": False}
        elif cur is not None:
            if line.startswith("Folder = "):
                cur["dir"] = line.split(" = ", 1)[1] == "+"
            elif line.startswith("Attributes = "):
                if line.split(" = ", 1)[1].startswith("D"):
                    cur["dir"] = True
            elif line.startswith("Size = "):
                v = line.split(" = ", 1)[1]
                cur["size"] = int(v) if v else None
            elif line.startswith("CRC = "):
                cur["crc"] = line.split(" = ", 1)[1].strip()
            elif line.startswith("Method = "):
                cur["method"] = line.split(" = ", 1)[1].strip()
            elif line.startswith("Encrypted = "):
                cur["encrypted"] = line.split(" = ", 1)[1] == "+"
    if cur is not None:
        items.append(cur)
    return items[1:]

def compare_items(tag, got, oracle):
    problems = []
    gmap = {}
    for it in got:
        if it.get("path") in gmap:
            problems.append("%s duplicate worker item %r" % (tag, it.get("path")))
        gmap[it.get("path")] = it
    omap = {}
    for it in oracle:
        if it["path"] in omap:
            problems.append("%s duplicate oracle item %r" % (tag, it["path"]))
        omap[it["path"]] = it
    if set(gmap) != set(omap):
        problems.append("%s path set differs: worker-only=%r oracle-only=%r" % (
            tag, sorted(set(gmap) - set(omap)), sorted(set(omap) - set(gmap))))
    for p, o in omap.items():
        w = gmap.get(p)
        if w is None:
            continue
        if bool(w.get("isDirectory")) != o["dir"]:
            problems.append("%s %s dir worker=%r oracle=%r" % (tag, p, w.get("isDirectory"), o["dir"]))
        if o["size"] is not None and not o["dir"]:
            if w.get("size") != o["size"] or w.get("hasSize") is not True:
                problems.append("%s %s size worker=%r/%r oracle=%r" % (
                    tag, p, w.get("size"), w.get("hasSize"), o["size"]))
        if o["crc"]:
            if w.get("hasCRC") is not True or ("%08X" % w.get("crc", 0)) != o["crc"]:
                problems.append("%s %s crc worker=%r oracle=%s" % (tag, p, w.get("crc"), o["crc"]))
        if o["method"] and not o["dir"]:
            if w.get("method") != o["method"]:
                problems.append("%s %s method worker=%r oracle=%r" % (tag, p, w.get("method"), o["method"]))
        if o["encrypted"] and not w.get("isEncrypted"):
            problems.append("%s %s not marked encrypted" % (tag, p))
        if o["dir"] and w.get("isEncrypted"):
            problems.append("%s %s directory marked encrypted" % (tag, p))
    return problems

def raw_frames(stdout):
    out = []
    i = 0
    while i + 4 <= len(stdout):
        n = struct.unpack(">I", stdout[i:i + 4])[0]
        i += 4
        if n == 0 or i + n > len(stdout):
            break
        chunk = stdout[i:i + n]
        i += n
        try:
            out.append(json.loads(chunk))
        except Exception:
            out.append({"type": "<bad json>"})
    return out

def check_origin(name, kind, module, expect_files, write_mode=False):
    print("== origin %s (%s) ==" % (name, "read-write manifest" if write_mode else "read-only manifest"))
    problems = []
    def add(cond, msg):
        if not cond:
            problems.append(msg)
    w = Worker(module)
    w.send({"type": "hello", "protocol": 1, "client": "wincom-e2e"})
    ack = w.recv()
    add(ack.get("type") == "helloAck", "helloAck missing: %r" % ack)
    add(ack.get("protocol") == 1 and ack.get("abiVersion") == 2, "protocol/abi mismatch")
    caps = ack.get("capabilities") or {}
    add(len(caps.get("formats", [])) == 63, "formats count %r" % len(caps.get("formats", [])))
    add(len(caps.get("codecs", [])) == 26, "codecs count %r" % len(caps.get("codecs", [])))
    add(len(caps.get("hashers", [])) == 17, "hashers count %r" % len(caps.get("hashers", [])))
    fnames = {f["name"] for f in caps.get("formats", [])}
    add("7z" in fnames and "zip" in fnames, "7z/zip not reported")
    raw_updates = {f["name"] for f in caps.get("formats", []) if f.get("canUpdate")}
    add("7z" in raw_updates and "zip" in raw_updates, "raw Core update flags missing")
    build = ack.get("manifest", {}).get("build", {})
    origin = build.get("origin", {})
    add(origin.get("kind") == kind, "manifest origin kind %r" % origin.get("kind"))
    add(origin.get("arch") == "amd64", "manifest origin arch %r" % origin.get("arch"))
    add(len(origin.get("files", [])) == expect_files, "manifest files count %r" % len(origin.get("files", [])))
    add(len(build.get("licenses", {})) >= 2, "manifest licenses missing")
    for key in ("manifestSha256", "releasePin", "version", "versionSource"):
        add(key in origin, "manifest origin missing " + key)
    adapter = build.get("adapter", {})
    if write_mode:
        add(adapter.get("readOnly") is False, "write adapter readOnly not false")
        add(adapter.get("writeOps") == ["extractApproved", "createToStage"], "write adapter writeOps %r" % adapter.get("writeOps"))
        add(adapter.get("implementedOps") == ["init", "capabilities", "inspect", "test", "extractApproved", "createToStage"], "write adapter implementedOps %r" % adapter.get("implementedOps"))
    else:
        add(adapter.get("readOnly") is True, "adapter readOnly not true")
        add(adapter.get("writeOps") == [], "adapter writeOps not empty")
        add(adapter.get("implementedOps") == ["init", "capabilities", "inspect", "test"], "adapter implementedOps %r" % adapter.get("implementedOps"))
    add(ack.get("limits", {}).get("maxFrameBytes") == 8 * 1024 * 1024, "frame limit mismatch")
    r, _ = w.request({"type": "capabilities", "id": 100})
    add(r.get("status") == "ok" and len((r.get("capabilities") or {}).get("formats", [])) == 63, "capabilities request failed")

    for base in ("sample.7z", "sample.zip"):
        path = os.path.join(FIX, base)
        r, prompts = w.request({"type": "inspect", "id": 1, "path": wpath(path)})
        add(prompts == 0, "%s inspect prompted" % base)
        if r.get("type") != "done" or r.get("status") != "ok":
            add(False, "%s inspect failed: %r" % (base, r))
            continue
        arch = r["archive"]
        add(arch["format"] == base.rsplit(".", 1)[1], "%s format %r" % (base, arch.get("format")))
        oracle = parse_oracle(os.path.join(FIX, base + ".list.txt"))
        problems.extend(compare_items(base, arch["items"], oracle))
        r, prompts = w.request({"type": "test", "id": 2, "path": wpath(path)})
        add(prompts == 0, "%s test prompted" % base)
        add(r.get("type") == "done" and r.get("status") == "ok", "%s test failed: %r" % (base, r))
        add(r.get("fileCount") == 6 and r.get("folderCount") == 3 and r.get("failureCount") == 0, "%s test counts %r" % (base, r))
        print("  %-10s inspect=%d items, test=ok, oracle items match" % (base, len(arch["items"])))

    r, _ = w.request({"type": "inspect", "id": 3, "path": wpath(os.path.join(FIX, "garbage.7z"))})
    add(r.get("type") == "done" and r.get("status") in ("notAnArchive", "failed"), "garbage inspect %r" % r)
    r, _ = w.request({"type": "test", "id": 4, "path": wpath(os.path.join(FIX, "garbage.7z"))})
    add(r.get("type") == "done" and r.get("status") != "ok", "garbage test %r" % r)
    r, _ = w.request({"type": "capabilities", "id": 5})
    add(r.get("status") == "ok", "worker unusable after garbage")

    enc7z = os.path.join(FIX, "enc.7z")
    enczip = os.path.join(FIX, "enc.zip")
    r, prompts = w.request({"type": "inspect", "id": 10, "path": wpath(enc7z)}, password=PASS)
    add(prompts == 1, "enc.7z inspect prompts=%d" % prompts)
    add(r.get("type") == "done" and r.get("status") == "ok", "enc.7z inspect %r" % r)
    if r.get("type") == "done" and r.get("status") == "ok":
        eitems = r["archive"]["items"]
        add(len(eitems) == 9, "enc.7z items=%d" % len(eitems))
        problems.extend(compare_items("enc.7z", eitems, parse_oracle(os.path.join(FIX, "enc.7z.list.txt"))))
    r, prompts = w.request({"type": "test", "id": 11, "path": wpath(enc7z)}, password=PASS)
    add(prompts == 1, "enc.7z test prompts=%d" % prompts)
    add(r.get("type") == "done" and r.get("status") == "ok" and r.get("fileCount") == 6 and r.get("folderCount") == 3, "enc.7z test %r" % r)
    print("  enc.7z     inspect/test ok, one prompt per request, oracle items match")

    r, prompts = w.request({"type": "inspect", "id": 12, "path": wpath(enczip)})
    add(prompts == 0, "enc.zip inspect prompts=%d" % prompts)
    add(r.get("type") == "done" and r.get("status") == "ok", "enc.zip inspect %r" % r)
    if r.get("type") == "done" and r.get("status") == "ok":
        zitems = r["archive"]["items"]
        add(len(zitems) == 9, "enc.zip items=%d" % len(zitems))
        problems.extend(compare_items("enc.zip", zitems, parse_oracle(os.path.join(FIX, "enc.zip.list.txt"))))
    r, prompts = w.request({"type": "test", "id": 13, "path": wpath(enczip)}, password=PASS)
    add(prompts == 1, "enc.zip test prompts=%d" % prompts)
    add(r.get("type") == "done" and r.get("status") == "ok" and r.get("fileCount") == 6 and r.get("folderCount") == 3, "enc.zip test %r" % r)
    print("  enc.zip    inspect plain, test ok with one prompt, oracle items match")

    r, prompts = w.request({"type": "inspect", "id": 14, "path": wpath(enc7z)}, password=WRONG)
    add(prompts == 1 and r.get("type") == "done" and r.get("status") == "wrongPassword", "enc.7z wrong-password inspect %r" % r)
    r, prompts = w.request({"type": "test", "id": 15, "path": wpath(enc7z)}, password=WRONG)
    add(prompts == 1 and r.get("type") == "done" and r.get("status") == "wrongPassword", "enc.7z wrong-password test %r" % r)
    r, prompts = w.request({"type": "test", "id": 16, "path": wpath(enczip)}, password=WRONG)
    add(prompts == 1, "enc.zip wrong-password prompts=%d" % prompts)
    add(r.get("type") == "done" and r.get("status") in ("failed", "wrongPassword"), "enc.zip wrong-password test %r" % r)
    print("  wrong-password: 7z header=wrongPassword, AES zip=%s (no strong pwd-vs-corrupt claim)" % r.get("status"))
    r, prompts = w.request({"type": "test", "id": 17, "path": wpath(enc7z)}, password=PASS)
    add(r.get("type") == "done" and r.get("status") == "ok", "enc.7z recovery after wrong password %r" % r)
    r, prompts = w.request({"type": "test", "id": 18, "path": wpath(enc7z)}, cancel_prompt=True)
    add(prompts == 1 and r.get("type") == "done" and r.get("status") == "cancelled", "prompt cancel %r" % r)
    r, _ = w.request({"type": "capabilities", "id": 19})
    add(r.get("status") == "ok", "worker unusable after prompt cancel")
    print("  prompt cancel: cancelled, worker still usable")

    samplew = wpath(os.path.join(FIX, "sample.7z"))
    negid = 30
    bad_maps = [
        ("duplicate index", [{"index": 0, "path": "in/a.txt", "kind": "file"}, {"index": 0, "path": "in/a.txt", "kind": "file"}]),
        ("duplicate path", [{"index": 0, "path": "in/a.txt", "kind": "file"}, {"index": 1, "path": "in/a.txt", "kind": "file"}]),
        ("escape path", [{"index": 0, "path": "../escape.txt", "kind": "file"}]),
        ("file link target", [{"index": 0, "path": "in/a.txt", "kind": "file", "linkTarget": "x"}]),
        ("unsafe symlink target", [{"index": 0, "path": "in/link", "kind": "symlink", "linkTarget": "../../outside"}]),
    ]
    for desc, entries in bad_maps:
        negid += 1
        r, _ = w.request({"type": "extractApproved", "id": negid, "path": samplew, "stageFd": 3,
                          "stageIdentity": "v1:0000000000000001:00000000000000000000000000000001", "entries": entries})
        add(r.get("type") == "error" and r.get("code") == "invalidApprovedMap", "negative map %s: %r" % (desc, r))
    negid += 1
    r, _ = w.request({"type": "extractApproved", "id": negid, "path": samplew, "stageFd": 3,
                      "stageIdentity": "v1:0000000000000001:00000000000000000000000000000001",
                      "entries": [{"index": 0, "path": "in/a.txt", "kind": "file"}]})
    add(r.get("type") == "error" and r.get("code") == "stageUnavailable", "uninherited stage handle: %r" % r)
    negid += 1
    r, _ = w.request({"type": "extractApproved", "id": negid, "path": samplew, "stageFd": 0,
                      "stageIdentity": "v1:0000000000000001:00000000000000000000000000000001", "entries": []})
    add(r.get("type") == "error" and r.get("code") == "invalidRequest", "zero stage handle: %r" % r)
    r, _ = w.request({"type": "capabilities", "id": 39})
    add(r.get("status") == "ok", "worker unusable after negative map/handle requests")
    print("  negative map/handle requests rejected, worker still usable")

    ops = os.path.join(WORK, "tmp-ops")
    shutil.rmtree(ops, ignore_errors=True)
    os.makedirs(ops)
    dest = os.path.join(ops, "extract-out")
    created = os.path.join(ops, "created.7z")
    r, _ = w.request({"type": "extract", "id": 20, "path": wpath(os.path.join(FIX, "sample.7z")), "destination": wpath(dest)})
    add((r.get("type") == "error" and r.get("code") == "unsupported") or (r.get("type") == "done" and r.get("status") == "unsupported"), "extract not fail-closed: %r" % r)
    add(not os.path.exists(dest), "extract created output")
    r, _ = w.request({"type": "create", "id": 21, "archive": wpath(created), "format": "7z", "inputs": [wpath(os.path.join(FIX, "sample.7z"))]})
    add((r.get("type") == "error" and r.get("code") == "unsupported") or (r.get("type") == "done" and r.get("status") == "unsupported"), "create not fail-closed: %r" % r)
    add(not os.path.exists(created), "create wrote an archive")
    shutil.rmtree(ops, ignore_errors=True)
    print("  extract/create: unsupported, zero files written")

    rc, err = w.close()
    add(rc == 0, "worker exit code %r" % rc)
    raw = b"".join(w.raw)
    for secret in (PASS, WRONG):
        add(secret.encode() not in raw, "password bytes leaked into stdout frames")
        add(secret.encode() not in err, "password bytes leaked into stderr")
    add(b"wincom:" not in err, "adapter debug output in stderr")
    if problems:
        print("  FAILURES:")
        for p in problems:
            print("   - %s" % p)
        return 1
    print("  PASS (%d frames, password absent from frames/stderr)" % len(w.raw))
    return 0

def run_worker_raw(module):
    p = subprocess.run(
        [WINE, EXE, "--module-dir", wpath(module)],
        input=b"", env=ENV, cwd=WORK, capture_output=True, timeout=90,
    )
    return p.returncode, p.stdout, p.stderr

def check_rejects():
    print("== manifest tamper rejection (worker must not start) ==")
    problems = []
    root = os.path.join(WORK, "reject")
    shutil.rmtree(root, ignore_errors=True)
    os.makedirs(root)
    src = os.path.join(WORK, "source-built")
    off = os.path.join(WORK, "official/x64")

    def copy(src_dir, name):
        dst = os.path.join(root, name)
        shutil.copytree(src_dir, dst)
        return dst

    cases = []
    # malformed manifest JSON: rejected before Init, stderr only, exit 2.
    d = copy(src, "malformed")
    open(os.path.join(d, "engine-build.json"), "w").write("{not json")
    cases.append(("malformed", d, "stderr"))
    # same-size Core tamper: hash mismatch during Init.
    d = copy(src, "core-hash")
    core = os.path.join(d, "NanaZip.Core.dll")
    data = bytearray(open(core, "rb").read())
    data[64] ^= 0xff
    open(core, "wb").write(data)
    cases.append(("core-hash", d, "frame"))
    # missing license file.
    d = copy(src, "license-missing")
    os.remove(os.path.join(d, "licenses", "NanaZip-License.md"))
    cases.append(("license-missing", d, "frame"))
    # read-only claim widened.
    d = copy(src, "writeop")
    p = os.path.join(d, "engine-build.json")
    m = json.load(open(p))
    m["adapter"]["writeOps"] = ["extract"]
    open(p, "w").write(json.dumps(m, indent=2) + "\n")
    cases.append(("writeop", d, "frame"))
    # source-built cannot claim an official PE version.
    d = copy(src, "version-spoof")
    p = os.path.join(d, "engine-build.json")
    m = json.load(open(p))
    m["origin"]["version"] = "7.0.1935.0"
    m["origin"]["versionSource"] = "pe-fileversion"
    m["origin"]["files"][0]["version"] = "7.0.1935.0"
    m["origin"]["files"][0]["versionSource"] = "pe-fileversion"
    open(p, "w").write(json.dumps(m, indent=2) + "\n")
    cases.append(("version-spoof", d, "frame"))
    # official manifest cannot drop its pinned version.
    d = copy(off, "official-version-dropped")
    p = os.path.join(d, "engine-build.json")
    m = json.load(open(p))
    m["origin"]["version"] = ""
    m["origin"]["versionSource"] = "none"
    open(p, "w").write(json.dumps(m, indent=2) + "\n")
    cases.append(("official-version-dropped", d, "frame"))
    # Read-write profile tampering must also be rejected, never silently
    # downgraded to a read-only or a widened write set.
    wsrc = os.path.join(WORK, "write-modules/source-built")
    for name, mutate in [
        ("write-illegal-op", lambda a: a.__setitem__("writeOps", ["extractApproved", "extract"])),
        ("write-missing-op", lambda a: a.__setitem__("writeOps", ["extractApproved"])),
        ("write-readonly-true", lambda a: a.__setitem__("readOnly", True)),
        ("write-impl-missing", lambda a: a.__setitem__("implementedOps", ["init", "capabilities", "inspect", "test", "extractApproved"])),
        ("write-impl-widened", lambda a: a.__setitem__("implementedOps", ["init", "capabilities", "inspect", "test", "extractApproved", "createToStage", "extract"])),
    ]:
        d = copy(wsrc, name)
        p = os.path.join(d, "engine-build.json")
        m = json.load(open(p))
        mutate(m["adapter"])
        open(p, "w").write(json.dumps(m, indent=2) + "\n")
        cases.append((name, d, "frame"))

    for name, d, want in cases:
        rc, out, err = run_worker_raw(d)
        frames = raw_frames(out)
        hello = any(f.get("type") == "helloAck" for f in frames)
        if rc == 0 or hello:
            problems.append("%s: worker started (rc=%r, helloAck=%r)" % (name, rc, hello))
            continue
        if want == "stderr":
            if rc != 2 or out.strip() != b"" or b"engine-build.json" not in err:
                problems.append("%s: rc=%r stdout=%r stderr=%r" % (name, rc, out[:80], err[:160]))
                continue
        else:
            if not any(f.get("type") == "error" and f.get("code") == "engineUnavailable" for f in frames):
                problems.append("%s: no engineUnavailable error frame (rc=%r, stdout=%r, stderr=%r)" % (name, rc, out[:120], err[:160]))
                continue
        print("  %-24s rejected rc=%d %s" % (name, rc, "stderr" if want == "stderr" else "error frame"))
    if problems:
        for p in problems:
            print("  - %s" % p)
        return 1
    return 0

def main():
    fails = 0
    fails += check_origin("source-built-amd64-read", "source-built", os.path.join(WORK, "source-built"), 1, False)
    fails += check_origin("official-msix-amd64-read", "official-msix", os.path.join(WORK, "official/x64"), 3, False)
    fails += check_origin("source-built-amd64-write", "source-built", os.path.join(WORK, "write-modules/source-built"), 1, True)
    fails += check_origin("official-msix-amd64-write", "official-msix", os.path.join(WORK, "write-modules/official-amd64"), 3, True)
    fails += check_rejects()
    print("TOTAL FAILURES:", fails)
    return 1 if fails else 0

if __name__ == "__main__":
    sys.exit(main())
PY
then
  echo "FAILED: protocol e2e / manifest rejection" >&2
  cat "$LOGS/e2e.out" >&2
  tail -30 "$LOGS/e2e.err" >&2
  exit 1
fi
cat "$LOGS/e2e.out"
if [ -s "$LOGS/e2e.err" ]; then
  echo "note: harness stderr captured in $LOGS/e2e.err" >&2
  tail -5 "$LOGS/e2e.err" >&2
fi

echo "== independent 7zz oracle check: staged-created archives and committed trees =="
if ! UNI_PASS="$UNI_PASS" ZIP_PASS="$ZIP_PASS" python3 - "$WORK" "$FIX" "$ORACLE" > "$LOGS/oracle-write-verify.out" 2>&1 <<'PY'
import hashlib, os, shutil, subprocess, sys, tempfile

WORK, FIX, ORACLE = sys.argv[1:4]
UNI_PASS = os.environ.get("UNI_PASS", "")
ZIP_PASS = os.environ.get("ZIP_PASS", "")
problems = []

def add(cond, msg):
    if not cond:
        problems.append(msg)

def run(args, expect_ok=True):
    p = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if (p.returncode == 0) != expect_ok:
        problems.append("%s -> rc=%d (want ok=%r): %s" % (" ".join(args[:4]), p.returncode, expect_ok, p.stdout.decode("utf-8", "replace")[:300]))
    return p

def tree(root):
    out = {}
    for base, dirs, files in os.walk(root):
        for d in dirs:
            rel = os.path.relpath(os.path.join(base, d), root).replace(os.sep, "/")
            out[rel] = ("dir", "")
        for f in files:
            full = os.path.join(base, f)
            rel = os.path.relpath(full, root).replace(os.sep, "/")
            out[rel] = ("file", hashlib.sha256(open(full, "rb").read()).hexdigest())
    return out

def compare_trees(tag, actual, expected):
    ta, te = tree(actual), tree(expected)
    add(ta == te, "%s tree mismatch: actual-only=%r expected-only=%r" % (
        tag, sorted(set(ta) - set(te))[:8], sorted(set(te) - set(ta))[:8]))
    if ta != te:
        for k in sorted(set(ta) & set(te)):
            if ta[k] != te[k]:
                problems.append("%s tree entry differs: %s" % (tag, k))
                break

def verify_created(label, folder, archive, passwd, markers, header_only=False):
    arc = os.path.join(WORK, "write-e2e", label, folder, archive)
    tag = label + "/" + archive
    if not os.path.isfile(arc):
        problems.append("missing created archive: " + arc)
        return
    if passwd is not None:
        run([ORACLE, "t", arc], expect_ok=False)
        if header_only:
            run([ORACLE, "l", arc], expect_ok=False)
        listing = run([ORACLE, "l", "-slt", "-p" + passwd, arc])
    else:
        run([ORACLE, "t", arc])
        listing = run([ORACLE, "l", "-slt", arc])
    text = listing.stdout.decode("utf-8", "replace")
    for marker in markers:
        add(marker in text, "%s listing missing %r" % (tag, marker))
    out = tempfile.mkdtemp(prefix="oracle-create-", dir=WORK)
    try:
        args = [ORACLE, "x", "-y"]
        if passwd is not None:
            args.append("-p" + passwd)
        args += ["-o" + out, arc]
        run(args)
        compare_trees(tag + " oracle-extract", os.path.join(out, "in"), os.path.join(FIX, "in"))
    finally:
        shutil.rmtree(out, ignore_errors=True)

def verify_extracted(label, folder):
    target = os.path.join(WORK, "write-e2e", label, folder, "in")
    compare_trees(label + "/" + folder, target, os.path.join(FIX, "in"))

for label in ("source-built", "official-amd64"):
    verify_created(label, "proto-create-7z-maximum-x7", "proto-7z-max.7z", None, ["LZMA2"])
    verify_created(label, "proto-create-7z-header-aes-x7", "proto-7z-header.7z", UNI_PASS, ["LZMA2"], header_only=True)
    verify_created(label, "direct-create-7z-maximum-x7", "created-7z-max.7z", None, ["LZMA2"])
    verify_created(label, "direct-create-7z-header-aes-x7", "created-7z-header.7z", UNI_PASS, ["LZMA2"], header_only=True)
    if label == "source-built":
        verify_created(label, "proto-create-zip-aes256-x5", "proto-zip-aes.zip", ZIP_PASS, ["AES-256"])
        verify_created(label, "proto-create-zip-zipcrypto-x5", "proto-zip-zc.zip", ZIP_PASS, ["ZipCrypto"])
        verify_created(label, "proto-create-zip-plain-x5", "proto-zip-plain.zip", None, ["Deflate"])
        verify_created(label, "direct-create-zip-aes256-x5", "created-zip-aes.zip", ZIP_PASS, ["AES-256"])
        verify_created(label, "direct-create-zip-zipcrypto-x5", "created-zip-zc.zip", ZIP_PASS, ["ZipCrypto"])
        verify_created(label, "direct-create-zip-plain-x5", "created-zip-plain.zip", None, ["Deflate"])
    else:
        print("official x64 ZIP creation is BLOCKED-by-Wine-11 (K7Base imports unimplemented SystemTimeToTzSpecificLocalTimeEx/TzSpecificLocalTimeToSystemTimeEx); 7z creation and all extraction trees checked")
    for folder in ("proto-extract-sample.7z", "proto-extract-sample.zip", "proto-extract-enc.7z",
                   "proto-extract-enc.zip", "proto-extract-enc-unicode.7z",
                   "direct-extract-sample.7z", "direct-extract-sample.zip",
                   "direct-extract-enc.7z", "direct-extract-enc.zip", "direct-extract-enc-unicode.7z"):
        verify_extracted(label, folder)

if problems:
    print("ORACLE FAILURES:")
    for p in problems:
        print(" - " + p)
    sys.exit(1)
print("oracle write verification ok: 2 origins x 7z creation + 2 origins x read/extract trees; ZIP creation verified on source-built only (official Wine limitation recorded)")
PY
then
  echo "FAILED: oracle verification of staged write outputs" >&2
  cat "$LOGS/oracle-write-verify.out" >&2
  exit 1
fi
cat "$LOGS/oracle-write-verify.out"

echo "== official x64 ZIP creation Wine probe (expected limitation, recorded not hidden) =="
MODW=$(winepath -w "$WRITE_MODULES/official-amd64")
FIXW=$(winepath -w "$FIX")
WORKERW=$(winepath -w "$BUILD/engine-worker-amd64.exe")
mkdir -p "$WORK/write-e2e/official-wine-zip-probe"
set +e
MYGOZIP_WINCOM_TEST_MODULE="$MODW" MYGOZIP_WINCOM_TEST_FIXTURES="$FIXW" \
MYGOZIP_WINCOM_TEST_WRITE_WORK="$(winepath -w "$WORK/write-e2e/official-wine-zip-probe")" \
MYGOZIP_WINCOM_TEST_WORKER="$WORKERW" MYGOZIP_WINCOM_TEST_WINE_ZIP_BLOCKED=1 MYGOZIP_WINCOM_TEST_WINE_ZIP_PROBE=1 \
  timeout 40 "$WINE_BIN" "$BUILD/wincom-tests-amd64.exe" -test.v -test.run "TestWinComWriteDirectCreate/zip-aes256-x5$" -test.timeout 30s \
  > "$LOGS/official-zip-wine-probe.out" 2> "$LOGS/official-zip-wine-probe.err"
probe_rc=$?
set -e
if [ "$probe_rc" -eq 0 ]; then
  echo "FAILED: official x64 ZIP creation unexpectedly passed; update the documented Wine limitation and skip/probe policy" >&2
  exit 1
fi
if ! grep -qE "SystemTimeToTzSpecificLocalTimeEx|TzSpecificLocalTimeToSystemTimeEx" "$LOGS/official-zip-wine-probe.err"; then
  echo "FAILED: official x64 ZIP probe failed for an unexpected reason (rc=$probe_rc)" >&2
  cat "$LOGS/official-zip-wine-probe.err" >&2
  exit 1
fi
echo "official x64 ZIP creation remains BLOCKED-by-Wine-11 (unimplemented K7Base timezone API; rc=$probe_rc); source-built ZIP creation verified by oracle"

echo "== ARM64 compile-only checks (never executed) =="
{
  file "$BUILD/engine-worker-arm64.exe"
  go version -m "$BUILD/engine-worker-arm64.exe" | grep -E "CGO_ENABLED|GOARCH|GOOS"
  file "$BUILD/engine-worker-amd64.exe"
  go version -m "$BUILD/engine-worker-amd64.exe" | grep -E "CGO_ENABLED|GOARCH|GOOS"
} > "$LOGS/arm64-check.txt"
cat "$LOGS/arm64-check.txt"
if ! grep -q "PE32+ executable (console) Aarch64" "$LOGS/arm64-check.txt"; then
  echo "FAILED: arm64 worker is not an AArch64 PE" >&2
  exit 1
fi

echo "windows read adapter and approved staged-write checks ok"
echo "logs: $LOGS"
