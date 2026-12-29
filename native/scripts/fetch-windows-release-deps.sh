#!/usr/bin/env bash
# Fetches the pinned official NanaZip 7.0.1935.0 x64 release package and stages
# only the official x64 Core set (NanaZip.Core.dll, NanaZip.Codecs.dll,
# K7Base.dll) plus the pinned license/readme texts for the Windows release
# build. It never fetches the source-built win-experiment Core, never handles
# arm64, never installs the MSIX and never touches a Wine prefix or the user's
# HOME. All downloads and outputs stay under the work directory (default
# tmp/volce-release-windows/deps); the bundle cache makes reruns idempotent.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../.." && pwd)
WORK="$ROOT/tmp/volce-release-windows/deps"
while [ $# -gt 0 ]; do
  case "$1" in
    --work)
      [ $# -ge 2 ] || { echo "fetch-windows-release-deps: --work needs a value" >&2; exit 2; }
      WORK=$2
      shift 2
      ;;
    -h|--help)
      echo "usage: native/scripts/fetch-windows-release-deps.sh [--work DIR]"
      echo "stages the pinned official NanaZip 7.0.1935.0 x64 Core DLLs and licenses under DIR/official/x64"
      exit 0
      ;;
    *)
      echo "fetch-windows-release-deps: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done
case "$WORK" in
  /*) ;;
  *) WORK="$ROOT/$WORK" ;;
esac

PY=${PYTHON:-}
if [ -z "$PY" ]; then
  if command -v python3 >/dev/null 2>&1; then PY=python3
  elif command -v python >/dev/null 2>&1; then PY=python
  else echo "fetch-windows-release-deps: Python 3 is required" >&2; exit 2
  fi
fi

exec "$PY" - "$ROOT" "$WORK" <<'PY'
import hashlib
import json
import os
import shutil
import sys
import tempfile
import time
import urllib.request
import zipfile

root, work = sys.argv[1], sys.argv[2]
pin_path = os.path.join(root, "native", "windows", "release-pin.json")
pin = json.load(open(pin_path, encoding="utf-8"))
origin_key = "official-msix-amd64"
origin = pin["origins"][origin_key]
bundle = pin["release"]["bundle"]
pkg = pin["release"]["packages"]["x64"]
out = os.path.join(work, "official", "x64")
dl = os.path.join(work, "download")
os.makedirs(os.path.join(out, "licenses"), exist_ok=True)
os.makedirs(dl, exist_ok=True)

def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    return h.hexdigest()

def check(path, sha, size, what):
    if not os.path.isfile(path) or os.path.islink(path):
        raise SystemExit(f"{what}: missing or not a regular file: {path}")
    got = os.path.getsize(path)
    if got != size:
        raise SystemExit(f"{what}: size mismatch: {got} != {size}")
    digest = sha256_file(path)
    if digest != sha:
        raise SystemExit(f"{what}: sha256 mismatch: {digest} != {sha}")

def download(url, dst, sha, size, what):
    if os.path.isfile(dst) and os.path.getsize(dst) == size and sha256_file(dst) == sha:
        print(f"{what}: using verified cached {os.path.basename(dst)}")
        return
    part = dst + ".part"
    for attempt in range(1, 6):
        try:
            print(f"{what}: downloading {url}")
            req = urllib.request.Request(url, headers={"User-Agent": "mygozip-windows-release"})
            with urllib.request.urlopen(req, timeout=180) as r, open(part, "wb") as f:
                shutil.copyfileobj(r, f, 1 << 20)
            check(part, sha, size, what)
            os.replace(part, dst)
            return
        except Exception as e:
            print(f"{what}: attempt {attempt} failed: {e}", file=sys.stderr)
            try:
                os.remove(part)
            except OSError:
                pass
            if attempt == 5:
                raise
            time.sleep(2 * attempt)

bundle_path = os.path.join(dl, bundle["name"])
download(bundle["url"], bundle_path, bundle["sha256"], bundle["bytes"], "msixbundle")
check(bundle_path, bundle["sha256"], bundle["bytes"], "msixbundle")
tmp = os.path.join(work, "tmp")
os.makedirs(tmp, exist_ok=True)
bdir = tempfile.mkdtemp(prefix="bundle-", dir=tmp)
mdir = tempfile.mkdtemp(prefix="x64-", dir=tmp)
try:
    with zipfile.ZipFile(bundle_path) as z:
        z.extractall(bdir)
    msix = os.path.join(bdir, pkg["name"])
    check(msix, pkg["sha256"], pkg["bytes"], "x64 msix")
    with zipfile.ZipFile(msix) as z:
        z.extractall(mdir)
    for f in origin["files"]:
        check(os.path.join(mdir, f["name"]), f["sha256"], f["bytes"], f["name"])
    for f in origin["files"]:
        shutil.copyfile(os.path.join(mdir, f["name"]), os.path.join(out, f["name"]))
    for key in origin["licenseKeys"]:
        lic = pin["licenses"][key]
        src = os.path.join(root, "native", "windows", "licenses", lic["path"])
        check(src, lic["sha256"], lic["bytes"], "license " + key)
        shutil.copyfile(src, os.path.join(out, "licenses", lic["path"]))
finally:
    shutil.rmtree(bdir, ignore_errors=True)
    shutil.rmtree(mdir, ignore_errors=True)
for f in origin["files"]:
    check(os.path.join(out, f["name"]), f["sha256"], f["bytes"], "staged " + f["name"])
for key in origin["licenseKeys"]:
    lic = pin["licenses"][key]
    check(os.path.join(out, "licenses", lic["path"]), lic["sha256"], lic["bytes"], "staged license " + key)
print("fetch-windows-release-deps ok: %s origin=%s files=%d licenses=%d" % (out, origin_key, len(origin["files"]), len(origin["licenseKeys"])))
for f in origin["files"]:
    print("  %s sha256=%s bytes=%s" % (f["name"], f["sha256"], f["bytes"]))
PY
