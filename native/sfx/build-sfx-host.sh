#!/usr/bin/env bash
# Build reproducible MyGoZip SFX host templates in a private tmp source copy.
#
# - The worker is built from the exact source commit (never a shared/sealed
#   worker); Core/support DLLs and licenses come from the pinned origins in
#   native/windows/release-pin.json (amd64 source-built preferred; arm64
#   official MSIX, compile/static only, never executed here). The pinned Core
#   binaries are NOT rebuilt from source here; see docs/legal/sfx-rebuilding.md.
# - Embedded runtime assets and the separate notices tree live only in a
#   private host source copy; nothing is written into the tracked source tree
#   and no binary/license copy is committed.
# - --source-tree copies the source root to the private host source copy with
#   exclusions: the work directory, top-level tmp/.scratch/.git and generated
#   dirs, and payload/cache/secret files. The source root is never modified and
#   the copy never recurses into the work directory. The work dir must stay
#   under <repo>/tmp.
# - Fresh-work policy: the builder never reuses, replaces or deletes existing
#   --work contents. --work must be absent or an existing empty, non-symlink
#   directory; any existing entry (templates/modules/bin, src-*, run dirs,
#   markers or unknown data) is refused before any source fetch or build. Use
#   a new unique --work directory for each run. All build outputs and staging
#   (source archive, host-src, postmerge, caps-module, wine prefixes,
#   assemble-sfx, template, templates.json, logs) are written inside one
#   private hidden per-run dir work/.run.XXXXXX/ created by mktemp -d. The
#   stable outputs (templates/, modules/<arch>/, bin/assemble-sfx) are created
#   at the end by native/sfx/publish-sfx.py, which opens --work and the run dir
#   with O_DIRECTORY|O_NOFOLLOW, verifies their recorded dev:ino identity,
#   requires templates/modules/bin to be absent (any pre-existing entry is
#   refused and left untouched), and creates dirs/files relative to the work
#   dirfd with O_NOFOLLOW / O_CREAT|O_EXCL (no overwrite). It journals every
#   created object (dev:ino) in the run dir. On failure (including INT/TERM)
#   cleanup removes only journaled regular files whose on-disk identity still
#   matches and rmdirs journaled directories only when empty; it never
#   recurses, never deletes unknown/planted/replaced entries, and keeps the
#   private run dir as a residual diagnostic (not auto-deleted; remove it
#   yourself; the next run needs a fresh --work). SIGKILL cannot be trapped and
#   leaves the same residual plus the incremental journal. This is not a
#   sandbox and does not claim universal same-UID race immunity for build-phase
#   writes inside the private run dir; every testable prepublish plant of the
#   publish parents or targets fails closed with zero writes/deletes outside
#   the work/run dirs.
# - Templates are unsigned, overlay-free, GUI-subsystem PE32+ files. Signing
#   the final assembled EXE is a separate release gate.
# - --manifest-mode full writes the host-Hello fields (capabilities/source/
#   patches/artifacts) into engine-build.json. basic mode omits them for
#   pure-runtime tests only (host Hello and the runtime reject a basic manifest).
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../.." && pwd)

ARCHS="amd64 arm64"
WORK="$ROOT/tmp/windows-sfx-runtime/build"
COMMIT=""
SOURCE_TREE=""
AMD64_ORIGIN="source-built-amd64"
APP_VERSION="0.1.0-dev"
CORE_ROOT=""
PREPARED_TREE=""
MANIFEST_MODE="full"
BUILT_AT=""
SRC=""
HOST=""
POST=""
CAPS_MODULE=""
CUR_TEMPLATE=""
CAPS_AMD64_SOURCE=""
RUN_DIR=""
WORK_ID=""
RUN_ID=""

usage() {
  cat <<'EOF'
usage: native/sfx/build-sfx-host.sh [options]
  --arch amd64|arm64|both   architectures to build (default both)
  --work DIR                private fresh work dir under <repo>/tmp (default tmp/windows-sfx-runtime/build);
                            must be absent or empty and not a symlink; existing entries are
                            never reused or deleted (use a new unique dir per run)
  --commit SHA              exact source commit to archive (default: clean HEAD)
  --source-tree DIR         use an already-extracted source tree (local/WIP tests only);
                            the source root may contain --work; the work dir and generated
                            tmp/.scratch/.git plus payload/cache/secret files are excluded
                            from the private host source copy, and the source is never modified
  --amd64-origin KEY        source-built-amd64 (default) or official-msix-amd64
  --core-root DIR           staged pinned Core origins (default tmp/windows-sfx-runtime/wincore);
                            explicit external input, not rebuilt from source and not copied
                            into the host source copy
  --prepared-tree DIR       prepared upstream source tree with .mygozip-prepared
                            (default tmp/native-engine-worker/src); explicit external input
  --manifest-mode MODE      full (default) or basic (pure-runtime tests only)
  --built-at TIMESTAMP      fixed builtAt fact (default: source commit time, else now)
  --app-version TEXT        createdBy.appVersion fact (default 0.1.0-dev)
  -h, --help                show this help

Rebuild guide: docs/legal/sfx-rebuilding.md (embedded as SOURCE_INSTRUCTIONS.md).
EOF
}

die() { echo "build-sfx-host: $*" >&2; exit 2; }

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --arch|--work|--commit|--source-tree|--amd64-origin|--core-root|--prepared-tree|--manifest-mode|--built-at|--app-version)
        [ $# -ge 2 ] || die "missing value for $1"
        case "$1" in
          --arch) ARCHS="$2" ;;
          --work) WORK="$2" ;;
          --commit) COMMIT="$2" ;;
          --source-tree) SOURCE_TREE="$2" ;;
          --amd64-origin) AMD64_ORIGIN="$2" ;;
          --core-root) CORE_ROOT="$2" ;;
          --prepared-tree) PREPARED_TREE="$2" ;;
          --manifest-mode) MANIFEST_MODE="$2" ;;
          --built-at) BUILT_AT="$2" ;;
          --app-version) APP_VERSION="$2" ;;
        esac
        shift 2
        ;;
      -h|--help) usage; exit 0 ;;
      *) echo "build-sfx-host: unknown argument: $1" >&2; usage >&2; exit 2 ;;
    esac
  done
  case "$ARCHS" in
    both) ARCHS="amd64 arm64" ;;
    amd64|arm64) ;;
    *) die "--arch must be amd64, arm64 or both" ;;
  esac
  case "$MANIFEST_MODE" in
    full|basic) ;;
    *) die "--manifest-mode must be full or basic" ;;
  esac
  case "$AMD64_ORIGIN" in
    source-built-amd64|official-msix-amd64) ;;
    *) die "--amd64-origin must be source-built-amd64 or official-msix-amd64" ;;
  esac
}

normalize_work() {
  # The work dir must stay under tmp/: never write build assets into tracked paths.
  # It must be a fresh non-symlink directory (absent or empty); existing
  # contents are never reused, replaced or deleted.
  while [ -n "$WORK" ] && [ "${WORK%/}" != "$WORK" ]; do WORK="${WORK%/}"; done
  [ -n "$WORK" ] || die "--work must be inside $ROOT/tmp"
  if [ -L "$WORK" ]; then
    die "--work is a symlink; pass a fresh non-symlink directory under <repo>/tmp"
  fi
  if [ -e "$WORK" ] && [ ! -d "$WORK" ]; then
    die "--work exists and is not a directory: $WORK"
  fi
  local real_root real_work
  real_root=$(cd "$ROOT" && pwd -P)
  if [ -e "$WORK" ]; then
    real_work=$(cd "$WORK" && pwd -P)
  else
    # Resolve the deepest existing parent without creating anything, so a path
    # outside tmp is refused before mkdir writes anything.
    local parent="$WORK" suffix="" base
    while [ ! -e "$parent" ]; do
      suffix="/$(basename "$parent")$suffix"
      parent=$(dirname "$parent")
    done
    base=$(cd "$parent" && pwd -P) || die "--work parent is not a directory: $parent"
    real_work="$base$suffix"
  fi
  case "$real_work/" in
    "$real_root/tmp/"*) ;;
    *) die "--work must be inside $ROOT/tmp" ;;
  esac
  mkdir -p "$real_root/tmp"
  if [ ! -e "$real_work" ]; then mkdir -p "$real_work" || die "can't create work dir: $real_work"; fi
  WORK=$(cd "$real_work" && pwd -P) || die "can't resolve work dir: $real_work"
}

# require_fresh_work enforces the fresh-work policy: the builder never reuses,
# replaces or deletes pre-existing work contents. --work must be empty; any
# existing entry (templates/modules/bin, src-*, run dirs, markers or unknown
# data) is refused before any source fetch or build. The caller must choose a
# new unique --work directory; this builder does not delete the old one.
require_fresh_work() {
  local entries
  entries=$(find "$WORK" -mindepth 1 -maxdepth 1 -print -quit) || die "can't inspect work dir: $WORK"
  if [ -n "$entries" ]; then
    die "--work is not fresh: $WORK already contains entries (existing output or unknown data is never reused or deleted); pass a new empty --work directory"
  fi
}

# file_id prints the DEV:INO identity of an existing non-symlink directory.
# The publish helper compares it before creating or removing anything.
file_id() {
  python3 - "$1" <<'PY'
import os, stat, sys
st = os.lstat(sys.argv[1])
if not stat.S_ISDIR(st.st_mode):
    raise SystemExit('not a non-symlink directory: %s' % sys.argv[1])
print('%d:%d' % (st.st_dev, st.st_ino))
PY
}

stage_core_root() {
  if [ -z "$CORE_ROOT" ]; then
    CORE_ROOT="$ROOT/tmp/windows-sfx-runtime/wincore"
  fi
  mkdir -p "$CORE_ROOT"
  CORE_ROOT=$(cd "$CORE_ROOT" && pwd -P)
  if [ ! -f "$CORE_ROOT/source-built/NanaZip.Core.dll" ] || [ ! -f "$CORE_ROOT/official/x64/NanaZip.Core.dll" ] || [ ! -f "$CORE_ROOT/official/arm64/NanaZip.Core.dll" ]; then
    echo "== staging pinned Windows Core origins into $CORE_ROOT =="
    MYGOZIP_WINCOM_WORK="$CORE_ROOT" "$ROOT/native/scripts/fetch-windows-core.sh"
  fi
}

resolve_source() {
  if [ -n "$SOURCE_TREE" ]; then
    [ -d "$SOURCE_TREE" ] || die "--source-tree is not a directory: $SOURCE_TREE"
    SRC=$(cd "$SOURCE_TREE" && pwd -P)
    if [ "$SRC" = "$WORK" ]; then
      die "--source-tree and --work resolve to the same directory: $SRC"
    fi
    COMMIT="${COMMIT:-local-tree}"
    [ -d "$SRC/cmd/mygozip-sfx" ] || die "source tree lacks cmd/mygozip-sfx: $SRC"
  else
    if [ -z "$COMMIT" ]; then
      if [ -n "$(git -C "$ROOT" status --porcelain)" ]; then
        die "working tree is dirty; commit first, pass --commit <sha>, or use --source-tree <dir>"
      fi
      COMMIT=$(git -C "$ROOT" rev-parse HEAD)
    fi
    git -C "$ROOT" cat-file -e "$COMMIT^{commit}" 2>/dev/null || die "unknown commit $COMMIT"
    [ -n "${RUN_DIR:-}" ] || die "internal: RUN_DIR is not set"
    SRC="$RUN_DIR/src-$COMMIT"
    [ ! -e "$SRC" ] || die "run source dir already exists: $SRC"
    mkdir -p "$SRC"
    git -C "$ROOT" archive "$COMMIT" | tar -x -C "$SRC"
  fi
  if [ -z "$BUILT_AT" ]; then
    if git -C "$ROOT" cat-file -e "$COMMIT^{commit}" 2>/dev/null; then
      BUILT_AT=$(git -C "$ROOT" show -s --format=%cI "$COMMIT")
    else
      BUILT_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    fi
  fi
  echo "source: $SRC (label: $COMMIT, builtAt: $BUILT_AT)"
}

# copy_source_tree copies the source root into a private host source copy.
# Exclusions: the work dir (and the destination), top-level tmp/.scratch/.git,
# generated/cache dirs, payload archives and secret-like files. The source is
# only read. The copy is refused if source and destination/work would alias.
copy_source_tree() {
  local src="$1" dst="$2" work="$3"
  python3 - "$src" "$dst" "$work" <<'PY'
import os, shutil, sys
src, dst, work = (os.path.realpath(p) for p in sys.argv[1:4])
def fail(msg):
    sys.stderr.write('build-sfx-host: ' + msg + '\n')
    sys.exit(2)
if src == work:
    fail('source tree and work dir resolve to the same directory: %s' % src)
if src == dst:
    fail('source and host copy are the same directory: %s' % src)
if os.path.commonpath([src, dst]) == dst:
    fail('host copy directory would contain the source tree: %s' % dst)
def rel_to(p, base):
    try:
        r = os.path.relpath(p, base)
    except ValueError:
        return None
    if r == os.curdir:
        return ''
    if r == os.pardir or r.startswith(os.pardir + os.sep):
        return None
    return r.replace(os.sep, '/')
work_rel = rel_to(work, src)
host_rel = rel_to(dst, src)
if work_rel == '':
    fail('source tree and work dir resolve to the same directory')
EXCLUDE_TOP = {'.git', 'tmp', '.scratch', 'node_modules', 'dist', '.cache'}
EXCLUDE_DIR_ANY = {'.git', '.cache', 'node_modules', '__pycache__'}
EXCLUDE_FILE_NAMES = {'.DS_Store', 'Thumbs.db'}
EXCLUDE_FILE_SUFFIX = ('.7z', '.zip', '.rar', '.tar', '.gz', '.tgz', '.xz', '.bz2',
                       '.zst', '.br', '.lz4', '.lz5', '.liz', '.cab', '.msix',
                       '.msixbundle', '.nupkg', '.exe', '.dll', '.pem', '.key',
                       '.p12', '.pfx')
def excluded(rel, is_dir, name):
    parts = rel.split('/')
    if parts[0] in EXCLUDE_TOP:
        return True
    if name in EXCLUDE_DIR_ANY:
        return True
    if name in EXCLUDE_FILE_NAMES or name == '.env' or name.startswith('.env.'):
        return True
    if work_rel and (rel == work_rel or rel.startswith(work_rel + '/')):
        return True
    if host_rel and (rel == host_rel or rel.startswith(host_rel + '/')):
        return True
    if not is_dir and name.lower().endswith(EXCLUDE_FILE_SUFFIX):
        return True
    return False
def norm(p):
    return p.replace(os.sep, '/')
if os.path.exists(dst):
    fail('host copy directory already exists: %s' % dst)
copied = 0
skipped = 0
for root, dirs, files in os.walk(src):
    relroot = norm(os.path.relpath(root, src))
    if relroot == '.':
        relroot = ''
    keep = []
    for d in dirs:
        rel = (relroot + '/' + d) if relroot else d
        if excluded(rel, True, d) or os.path.islink(os.path.join(root, d)):
            skipped += 1
        else:
            keep.append(d)
    dirs[:] = keep
    for f in files:
        rel = (relroot + '/' + f) if relroot else f
        full = os.path.join(root, f)
        if excluded(rel, False, f) or os.path.islink(full) or not os.path.isfile(full):
            skipped += 1
            continue
        out = os.path.join(dst, rel.replace('/', os.sep))
        os.makedirs(os.path.dirname(out), exist_ok=True)
        shutil.copy2(full, out)
        copied += 1
REQUIRED = ['cmd/mygozip-sfx', 'internal/sfxruntime', 'internal/enginehost', 'go.mod',
            'LICENSE', 'THIRD_PARTY_NOTICES.md', 'docs/legal/sfx-rebuilding.md',
            'docs/legal/rebuilding.md', 'native/licenses/README.md',
            'native/licenses/manifest.json', 'native/licenses/texts',
            'native/windows/licenses']
missing = [r for r in REQUIRED if not os.path.exists(os.path.join(dst, r))]
if missing:
    sys.stderr.write('build-sfx-host: host source copy is missing required build inputs: %s\n' % ', '.join(missing))
    sys.exit(2)
print('source copy: %d files copied, %d entries excluded (work=%s)' % (copied, skipped, work_rel or '<outside source>'))
PY
}
dump_capabilities() {
  local mod="$1" out="$2" prefix="$3"
  rm -rf -- "$prefix"
  mkdir -p "$prefix"
  local winmod
  winmod=$(WINEPREFIX="$prefix" WINEARCH=win64 winepath -w "$mod" 2>/dev/null || true)
  if [ -z "$winmod" ]; then
    echo "build-sfx-host: winepath failed for $mod" >&2
    return 1
  fi
  if ! ( WINEPREFIX="$prefix" WINEARCH=win64 WINEDEBUG=-all wine "$mod/engine-worker.exe" --module-dir "$winmod" --dump-capabilities > "$out" 2> "$out.err" ); then
    echo "build-sfx-host: worker --dump-capabilities failed (see $out.err)" >&2
    tail -5 "$out.err" >&2 || true
    return 1
  fi
  python3 - "$out" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
if not doc.get('formats') or not isinstance(doc.get('formats'), list):
    raise SystemExit('capabilities dump has no formats')
print('capabilities: %d formats, %d codecs, %d hashers' % (len(doc.get('formats', [])), len(doc.get('codecs', [])), len(doc.get('hashers', []))))
PY
}

# caps_source_label maps the recorded capabilities input token to the
# templates.json provenance label. The token is written next to caps-amd64.json
# by the producer of that dump, so the label always names the actual input.
caps_source_label() {
  case "$1" in
    this-build-amd64-module:source-built-amd64) echo "source-built-amd64-live-dump-derived-expected-unverified" ;;
    this-build-amd64-module:official-msix-amd64) echo "official-msix-amd64-live-dump-derived-expected-unverified" ;;
    official-x64-msix-module) echo "official-x64-live-dump-derived-expected-unverified" ;;
    *) echo "build-sfx-host: unknown capabilities input provenance: $1" >&2; return 1 ;;
  esac
}

caps_input_origin() {
  case "$1" in
    this-build-amd64-module:*) echo "${1#this-build-amd64-module:}" ;;
    official-x64-msix-module) echo "official-msix-x64" ;;
    *) echo "unknown"; return 1 ;;
  esac
}

# Build an x64 official module only to derive capabilities for the arm64
# compile/static manifest when no amd64 module is built in this run (the ARM64
# worker is never executed here). The token records this official input.
ensure_amd64_caps() {
  if [ -f "$OUT/caps-amd64.json" ] && [ "$(cat "$OUT/caps-amd64.source" 2>/dev/null || true)" = "official-x64-msix-module" ]; then
    return 0
  fi
  local mod="$RUN_DIR/caps-module-amd64"
  CAPS_MODULE="$mod"
  rm -rf -- "$mod"
  mkdir -p "$mod/licenses"
  local src="$CORE_ROOT/official/x64"
  for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp -- "$src/$f" "$mod/$f"; done
  cp -- "$src"/licenses/* "$mod/licenses/"
  ( cd "$SRC/native/worker" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -o "$mod/engine-worker.exe" . )
  node "$SRC/native/scripts/write-windows-manifest.mjs" --module "$mod" --origin official-msix-amd64 --adapter-mode readWrite > "$OUT/manifest-caps-amd64.log"
  rm -f "$OUT/caps-amd64.json" "$OUT/caps-amd64.source"
  dump_capabilities "$mod" "$OUT/caps-amd64.json" "$RUN_DIR/wine-caps-amd64"
  printf 'official-x64-msix-module\n' > "$OUT/caps-amd64.source"
  CAPS_MODULE=""
}

merge_full_manifest() {
  local mod="$1" arch="$2" caps="$3" file_count="$4"
  python3 - "$mod" "$arch" "$caps" "$SRC" "$BUILT_AT" "$file_count" "$PREPARED_TREE" <<'PY'
import hashlib, json, os, sys
mod, arch, caps_path, src, built_at, file_count, prepared = sys.argv[1:8]
manifest_path = os.path.join(mod, 'engine-build.json')
doc = json.load(open(manifest_path))
source = json.load(open(os.path.join(src, 'native', 'worker', 'manifest_source.json')))
patch_concat = b''
patches = []
for p in source['patches']:
    full = os.path.join(src, 'native', p['file'])
    data = open(full, 'rb').read()
    got = hashlib.sha256(data).hexdigest()
    if got != p['sha256']:
        raise SystemExit('patch hash mismatch for %s: %s != %s' % (p['file'], got, p['sha256']))
    patch_concat += data
    patches.append({'file': p['file'], 'sha256': p['sha256']})
patch_overall = hashlib.sha256(patch_concat).hexdigest()
marker_path = os.path.join(prepared, '.mygozip-prepared')
marker = {}
for line in open(marker_path).read().strip().split('\n'):
    if '=' in line:
        k, v = line.split('=', 1)
        marker[k] = v
if marker.get('commit') != source['upstream']['commit']:
    raise SystemExit('prepared tree commit %r does not match %r' % (marker.get('commit'), source['upstream']['commit']))
if marker.get('mile') != source['dependency']['commit']:
    raise SystemExit('prepared tree mile commit %r does not match %r' % (marker.get('mile'), source['dependency']['commit']))
if marker.get('patches') != patch_overall:
    raise SystemExit('prepared tree patch overall %r does not match computed %r' % (marker.get('patches'), patch_overall))
def sha_file(path):
    h = hashlib.sha256()
    n = 0
    with open(path, 'rb') as f:
        while True:
            b = f.read(1 << 20)
            if not b:
                break
            h.update(b)
            n += len(b)
    return h.hexdigest(), n
artifacts = {}
rel_paths = ['engine-worker.exe', 'NanaZip.Core.dll']
for name in sorted(os.listdir(mod)):
    if name.endswith('.dll') and name != 'NanaZip.Core.dll':
        rel_paths.append(name)
lic_dir = os.path.join(mod, 'licenses')
if os.path.isdir(lic_dir):
    for root, _, files in os.walk(lic_dir):
        for name in sorted(files):
            rel = os.path.relpath(os.path.join(root, name), mod).replace(os.sep, '/')
            rel_paths.append(rel)
for rel in rel_paths:
    full = os.path.join(mod, rel.replace('/', os.sep))
    sha, size = sha_file(full)
    artifacts['runtime/' + rel] = {'sha256': sha, 'bytes': size}
caps = json.load(open(caps_path))
doc['builtAt'] = built_at
doc['source'] = {
    'preparedTreeCommit': source['upstream']['commit'],
    'fileCount': int(file_count),
    'patchOverallSha256': patch_overall,
    'mileMobilityCommit': source['dependency']['commit'],
}
doc['patches'] = patches
doc['artifacts'] = artifacts
doc['capabilities'] = caps
with open(manifest_path, 'w') as f:
    json.dump(doc, f, indent=2)
    f.write('\n')
print('full engine-build.json: source=%s patches=%d artifacts=%d' % (source['upstream']['commit'][:12], len(patches), len(artifacts)))
PY
}
# populate_notices fills the private host source copy's notices tree from the
# tracked texts. It never touches the runtime module, embed dir or engine-build.
populate_notices() {
  local host="$1" arch="$2" origin="$3" commit="$4" mode="$5"
  local notices="$host/cmd/mygozip-sfx/assets/notices"
  rm -rf -- "$notices"
  mkdir -p "$notices/licenses"
  cp -- "$host/LICENSE" "$notices/LICENSE"
  cp -- "$host/THIRD_PARTY_NOTICES.md" "$notices/THIRD_PARTY_NOTICES.md"
  cp -- "$host/docs/legal/sfx-rebuilding.md" "$notices/SOURCE_INSTRUCTIONS.md"
  cp -- "$host/docs/legal/rebuilding.md" "$notices/REBUILDING-MACOS.md"
  cp -- "$host/native/licenses/README.md" "$notices/licenses/README.md"
  cp -- "$host/native/licenses/manifest.json" "$notices/licenses/manifest.json"
  cp -- "$host/native/licenses/texts/"* "$notices/licenses/"
  cp -- "$host/native/windows/licenses/"* "$notices/licenses/"
  python3 - "$notices/NOTICES.txt" "$arch" "$origin" "$commit" "$mode" <<'PY'
import sys
out, arch, origin, commit, mode = sys.argv[1:6]
lines = [
    'MyGoZip SFX host - licenses, notices and source information',
    '',
    'This SFX host template embeds:',
    '  - the MyGoZip SFX host program (original MyGoZip code: MIT License, see LICENSE);',
    '  - the engine worker binary built from mygozip/native/worker with the Go toolchain;',
    '  - NanaZip Core/support DLLs from the pinned NanaZip origin (see engine-build.json origin);',
    '  - runtime licenses in the module directory (licenses/).',
    '',
    'Rebuild and source instructions:',
    '  - SOURCE_INSTRUCTIONS.md is the Windows SFX host rebuild guide (docs/legal/sfx-rebuilding.md);',
    '    it lists the pinned inputs, builder options and the unresolved Core rebuild/repin limit.',
    '  - REBUILDING-MACOS.md is the existing macOS app rebuild guide (docs/legal/rebuilding.md,',
    '    unchanged); it is not a Windows/SFX guide.',
    '  - this EXE does not bundle an upstream source archive; the corresponding-source and',
    '    rebuild steps are documented in SOURCE_INSTRUCTIONS.md.',
    '',
    'Bundled Go code (host and worker):',
    '  - Go standard library: BSD-3-Clause + Go PATENTS',
    '    (licenses/Go-1.27.3-LICENSE.txt, licenses/Go-1.27.3-PATENTS.txt);',
    '  - golang.org/x/sys v0.50.0: BSD-3-Clause + Go PATENTS',
    '    (licenses/x-sys-v0.50.0-LICENSE.txt, licenses/x-sys-v0.50.0-PATENTS.txt);',
    '  - golang.org/x/text v0.43.0: BSD-3-Clause + Go PATENTS',
    '    (licenses/x-text-v0.43.0-LICENSE.txt, licenses/x-text-v0.43.0-PATENTS.txt).',
    '',
    'NanaZip / engine sources and LGPL corresponding-source information:',
    '  - NanaZip tag 7.0.1935.0, tag object 5a02ab42a74cd9feb9fd25f23f0bf4d8b449447b,',
    '    commit b41904d1c7d5ea8401af91b107f8f6c9411d3df5;',
    '  - prepared source tree patches: 0001-restore-upstream-7zip-posix-files (12c9de07...),',
    '    0002-port-nanazip-modifications-to-posix (1e81f510...);',
    '    patch overall SHA-256 5cf93de72a1fc26b31e565e6425f49bf9f800355c657553099d096035deaf91f;',
    '  - Mile.Mobility commit e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce (MIT);',
    '  - NanaZip own MIT + 7-Zip License (LGPL-2.1+, unRAR restriction) in',
    '    licenses/NanaZip-License.md and licenses/LGPL-2.1.txt;',
    '  - upstream source: https://github.com/M2Team/NanaZip.git (commit b41904d1...);',
    '  - Core/support DLLs are pinned by native/windows/release-pin.json; the builder uses',
    '    the pinned origins and does not rebuild the pinned Core from source. Core full-source',
    '    rebuild/repin remains unresolved; do not substitute arbitrary DLLs or a new pin.',
    '  - license inventory: licenses/README.md and licenses/manifest.json (texts under licenses/).',
    '',
    'This host template: arch=%s origin=%s source=%s manifestMode=%s.' % (arch, origin, commit, mode),
    '',
    'This is an engineering inventory, not a legal opinion or compliance certification;',
    'operator/legal review remains a release gate. Templates are unsigned; Wine is x64',
    'simulation only; ARM64 capabilities are expected/unverified and ARM64 is not executed.',
    '',
]
open(out, 'w').write('\n'.join(lines))
PY
}

write_templates_json() {
  python3 - "$OUT" <<'PY'
import json, os, sys
out = sys.argv[1]
entries = [json.loads(line) for line in open(os.path.join(out, 'entries.jsonl')) if line.strip()]
doc = {
  'schema': 1,
  'note': 'Unsigned SFX host templates. Signing the final assembled EXE is a separate release gate; template-before-sign + append is forbidden.',
  'capabilitiesProvenance': 'amd64 capabilities are a live worker --dump-capabilities under Wine (simulation, not a real Windows machine); capabilitiesRealWindowsVerified is false. arm64 capabilities are expected/unverified values derived from the amd64 capabilities dump named in capabilitiesSource/capabilitiesInputOrigin: this build\'s amd64 module dump (source-built-amd64 or official-msix-amd64) when amd64 is built, otherwise the official x64 MSIX dump. The arm64 worker is compile/static only and is never executed here. The native worker compares the live capabilities it loaded against the full manifest declared capabilities (DeepEqual) and the enginehost host compares the worker Hello ack/completion capabilities against the build manifest capabilities (DeepEqual); both fail closed. A formal arm64 release still requires a target dump and real-machine gate.',
  'templateBuildId': 'mygozip-sfx-host-v1',
  'templates': entries,
}
with open(os.path.join(out, 'templates.json'), 'w') as f:
  json.dump(doc, f, indent=2)
  f.write('\n')
print(json.dumps(doc, indent=2))
PY
}

# cleanup_on_failure removes only identity-matched objects this invocation
# published, using the dirfd-based publish helper and its journal (dev:ino per
# created file/dir). It never recursively deletes a directory, never deletes
# unknown/planted/replaced entries, and keeps the private run dir as a residual
# diagnostic (not auto-deleted; remove it yourself). The next run still needs a
# fresh --work. SIGKILL cannot be trapped and leaves the same residual; the
# journal is written incrementally so a partial publish can be inspected and
# cleaned manually with native/sfx/publish-sfx.py cleanup.
cleanup_on_failure() {
  local rc=$?
  if [ "$rc" -ne 0 ]; then
    if [ -n "${WORK:-}" ] && [ -n "${WORK_ID:-}" ] && [ -n "${RUN_DIR:-}" ] && [ -n "${RUN_ID:-}" ]; then
      if [ -f "$HERE/publish-sfx.py" ]; then
        python3 "$HERE/publish-sfx.py" cleanup \
          --work "$WORK" --work-id "$WORK_ID" \
          --run "$RUN_DIR" --run-id "$RUN_ID" >&2 || true
      fi
      echo "build-sfx-host: cleanup removed only identity-matched published files; private run dir kept as residual diagnostic (not auto-deleted): $RUN_DIR" >&2
    fi
  fi
  exit "$rc"
}
build_arch() {
  local arch="$1" origin
  case "$arch" in
    amd64) origin="$AMD64_ORIGIN" ;;
    arm64) origin="official-msix-arm64" ;;
  esac
  local MOD="$RUN_DIR/modules/$arch"
  rm -rf -- "$MOD"
  mkdir -p "$MOD/licenses"
  local csrc
  case "$origin" in
    source-built-amd64)
      csrc="$CORE_ROOT/source-built"
      [ -f "$csrc/NanaZip.Core.dll" ] || die "missing $csrc/NanaZip.Core.dll; run native/scripts/win-probe.sh or pass --core-root"
      cp -- "$csrc/NanaZip.Core.dll" "$MOD/NanaZip.Core.dll"
      cp -- "$csrc"/licenses/* "$MOD/licenses/"
      ;;
    official-msix-amd64)
      csrc="$CORE_ROOT/official/x64"
      for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp -- "$csrc/$f" "$MOD/$f"; done
      cp -- "$csrc"/licenses/* "$MOD/licenses/"
      ;;
    official-msix-arm64)
      csrc="$CORE_ROOT/official/arm64"
      for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp -- "$csrc/$f" "$MOD/$f"; done
      cp -- "$csrc"/licenses/* "$MOD/licenses/"
      ;;
    *) die "unsupported origin $origin" ;;
  esac

  echo "== building Windows worker ($arch) from $COMMIT =="
  ( cd "$SRC/native/worker" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -buildvcs=false -o "$MOD/engine-worker.exe" . )
  python3 "$HERE/pe_check.py" --expect-arch "$arch" "$MOD/engine-worker.exe" > "$OUT/pe-worker-$arch.json"

  echo "== writing engine-build.json ($arch, $origin, $MANIFEST_MODE) =="
  node "$SRC/native/scripts/write-windows-manifest.mjs" --module "$MOD" --origin "$origin" --adapter-mode readWrite > "$OUT/manifest-$arch.log"

  local caps_source="absent-basic-manifest" caps_input_origin="none" caps_executed="false"
  if [ "$MANIFEST_MODE" = "full" ]; then
    if [ "$arch" = "amd64" ]; then
      rm -f "$OUT/caps-amd64.source"
      dump_capabilities "$MOD" "$OUT/caps-amd64.json" "$RUN_DIR/wine-amd64"
      printf 'this-build-amd64-module:%s\n' "$origin" > "$OUT/caps-amd64.source"
      CAPS_AMD64_SOURCE="this-build-amd64-module:$origin"
      caps_source="wine-amd64-live-dump-of-this-module"
      caps_input_origin="$origin"
      caps_executed="true"
    else
      if [ -z "$CAPS_AMD64_SOURCE" ]; then
        ensure_amd64_caps
        CAPS_AMD64_SOURCE=$(cat "$OUT/caps-amd64.source")
      fi
      caps_source=$(caps_source_label "$CAPS_AMD64_SOURCE") || die "can't derive arm64 capabilities provenance from $CAPS_AMD64_SOURCE"
      caps_input_origin=$(caps_input_origin "$CAPS_AMD64_SOURCE") || die "can't derive arm64 capabilities input origin from $CAPS_AMD64_SOURCE"
    fi
    merge_full_manifest "$MOD" "$arch" "$OUT/caps-amd64.json" "$FILE_COUNT"
    # Prove the built worker accepts the full manifest it will send at Hello.
    # Artifact keys are relative to filepath.Dir(moduleDir) with the module
    # directory's base name (runtime in the SFX layout), so run the worker from
    # a copy whose directory is named runtime.
    if [ "$arch" = "amd64" ]; then
      POST="$RUN_DIR/postmerge-$arch"
      rm -rf -- "$POST"
      mkdir -p "$POST"
      cp -R -- "$MOD" "$POST/runtime"
      dump_capabilities "$POST/runtime" "$OUT/caps-postmerge-amd64.json" "$RUN_DIR/wine-amd64-postmerge"
      python3 - "$OUT/caps-amd64.json" "$OUT/caps-postmerge-amd64.json" <<'PY'
import json, sys
a = json.load(open(sys.argv[1])); b = json.load(open(sys.argv[2]))
if a != b:
    raise SystemExit('capabilities changed after full manifest merge')
PY
      POST=""
    fi
  fi

  HOST="$RUN_DIR/host-src-$arch"
  rm -rf -- "$HOST"
  copy_source_tree "$SRC" "$HOST" "$WORK"
  rm -rf -- "$HOST/cmd/mygozip-sfx/assets/embed"
  mkdir -p "$HOST/cmd/mygozip-sfx/assets/embed"
  cp -R -- "$MOD"/. "$HOST/cmd/mygozip-sfx/assets/embed/"
  populate_notices "$HOST" "$arch" "$origin" "$COMMIT" "$MANIFEST_MODE"
  ( cd "$HOST" && GOWORK=off go test ./cmd/mygozip-sfx/assets ) > "$OUT/notices-test-$arch.log" 2>&1 || { echo "build-sfx-host: embedded notices test failed" >&2; cat "$OUT/notices-test-$arch.log" >&2; exit 2; }

  echo "== building SFX host template ($arch) =="
  mkdir -p "$OUT"
  CUR_TEMPLATE="$OUT/mygozip-sfx-$arch.exe"
  ( cd "$HOST" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags "-s -w -H=windowsgui" -o "$CUR_TEMPLATE" ./cmd/mygozip-sfx )
  python3 "$HERE/pe_check.py" --expect-arch "$arch" --expect-subsystem 2 --no-overlay --no-cert --no-nanazip-import "$CUR_TEMPLATE" > "$OUT/pe-host-$arch.json"
  # The host must embed the exact module metadata (not the source placeholder),
  # the notices index, the project LICENSE, and both rebuild guides.
  python3 - "$CUR_TEMPLATE" "$MOD/engine-build.json" <<'PY'
import sys
data = open(sys.argv[1], 'rb').read()
eb = open(sys.argv[2], 'rb').read()
if eb not in data:
    raise SystemExit('host template does not embed the module engine-build.json')
if b'placeholder: no runtime assets' in data:
    raise SystemExit('host template still embeds the source placeholder')
if b'MyGoZip SFX host - licenses, notices and source information' not in data:
    raise SystemExit('host template does not embed NOTICES.txt')
if b'Copyright (c) 2026 MyGoZip contributors' not in data:
    raise SystemExit('host template does not embed the project LICENSE')
if b'MyGoZip Windows SFX host rebuild guide' not in data:
    raise SystemExit('host template does not embed the SFX rebuild guide (SOURCE_INSTRUCTIONS.md)')
if 'MyGoZip 源码重建、替换与对应源码说明'.encode('utf-8') not in data:
    raise SystemExit('host template does not embed the macOS rebuild guide (REBUILDING-MACOS.md)')
if b'notices placeholder' in data:
    raise SystemExit('host template still embeds the notices placeholder')
PY
  # Outputs stay in the private run dir; the stable work outputs are published
  # once at the end by native/sfx/publish-sfx.py (dirfd/noFollow/O_EXCL).
  CUR_TEMPLATE=""
  "$RUN_DIR/bin/assemble-sfx" --describe --module "$MOD" --arch "$arch" > "$OUT/describe-$arch.json"

  python3 - "$OUT" "$arch" "$origin" "$APP_VERSION" "$COMMIT" "$MANIFEST_MODE" "$caps_source" "$caps_input_origin" "$caps_executed" <<'PY' >> "$OUT/entries.jsonl"
import hashlib, json, os, sys
out, arch, origin, app_version, commit, mode, caps_source, caps_input_origin, caps_executed = sys.argv[1:10]
path = os.path.join(out, 'mygozip-sfx-%s.exe' % arch)
data = open(path, 'rb').read()
desc = json.load(open(os.path.join(out, 'describe-%s.json' % arch)))
pe = json.load(open(os.path.join(out, 'pe-host-%s.json' % arch)))
entry = {
  'arch': arch, 'file': os.path.basename(path), 'sha256': hashlib.sha256(data).hexdigest(),
  'bytes': len(data), 'origin': origin, 'engineBuildId': desc['engineBuildId'],
  'resources': desc['resources'], 'appVersion': app_version, 'sourceCommit': commit,
  'templateBuildId': 'mygozip-sfx-host-v1', 'subsystem': pe['subsystem'],
  'machine': pe['machineName'], 'overlayBytes': pe['overlayBytes'],
  'imports': pe['imports'], 'manifestMode': mode,
  'capabilitiesSource': caps_source,
  'capabilitiesInputOrigin': caps_input_origin,
  'capabilitiesExecutedOnTargetArch': caps_executed == 'true',
  'capabilitiesRealWindowsVerified': False,
}
print(json.dumps(entry, sort_keys=True))
PY
  HOST=""
}

main() {
  parse_args "$@"
  trap cleanup_on_failure EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  normalize_work
  require_fresh_work
  WORK_ID=$(file_id "$WORK") || die "can't record work dir identity: $WORK"
  RUN_DIR=$(mktemp -d "$WORK/.run.XXXXXX") || die "can't create a private run directory under $WORK"
  RUN_ID=$(file_id "$RUN_DIR") || die "can't record run dir identity: $RUN_DIR"
  OUT="$RUN_DIR/out"
  mkdir -p "$OUT" "$RUN_DIR/modules" "$RUN_DIR/bin"
  resolve_source
  stage_core_root

  echo "== building assemble-sfx helper from the exact source =="
  ( cd "$SRC" && GOWORK=off go build -trimpath -buildvcs=false -o "$RUN_DIR/bin/assemble-sfx" ./native/sfx/assemble-sfx )

  # The full manifest's source.fileCount must be the real prepared-tree count
  # (same algorithm as native/scripts/write-build-manifest.mjs: regular files
  # recursively, excluding .git). A missing or mismatched prepared tree is an
  # error, never a fabricated 0.
  if [ -z "$PREPARED_TREE" ]; then
    PREPARED_TREE="$ROOT/tmp/native-engine-worker/src"
  fi
  FILE_COUNT=0
  if [ "$MANIFEST_MODE" = "full" ]; then
    [ -d "$PREPARED_TREE" ] || die "prepared source tree missing at $PREPARED_TREE; run native/scripts/fetch-sources.sh or pass --prepared-tree"
    [ -f "$PREPARED_TREE/.mygozip-prepared" ] || die "$PREPARED_TREE/.mygozip-prepared is missing"
    FILE_COUNT=$(python3 - "$PREPARED_TREE" <<'PY'
import os, sys
root = sys.argv[1]
count = 0
for cur, dirs, files in os.walk(root):
    dirs[:] = [d for d in dirs if d != '.git']
    count += len(files)
print(count)
PY
)
    [ "$FILE_COUNT" -gt 0 ] || die "prepared tree has no files"
  fi

  : > "$OUT/entries.jsonl"
  for arch in $ARCHS; do
    build_arch "$arch"
  done
  write_templates_json
  python3 "$HERE/publish-sfx.py" publish \
    --work "$WORK" --work-id "$WORK_ID" \
    --run "$RUN_DIR" --run-id "$RUN_ID" \
    --archs "$ARCHS"
  echo "templates published under $WORK/templates (private tmp; never commit binaries); run dir $RUN_DIR kept as evidence"

}

# Test-only library mode: source this script with MYGOZIP_SFX_BUILD_LIB_ONLY=1
# to call the builder helpers (labels, source copy, notices) on tiny fixtures.
if [ "${MYGOZIP_SFX_BUILD_LIB_ONLY:-0}" = "1" ]; then
  return 0 2>/dev/null || exit 0
fi
main "$@"
