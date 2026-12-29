#!/usr/bin/env bash
# Build reproducible MyGoZip SFX host templates in a private tmp source copy.
#
# - The worker is built from the exact source commit (never a shared/sealed
#   worker); Core/support DLLs and licenses come from the pinned origins in
#   native/windows/release-pin.json (amd64 source-built preferred; arm64
#   official MSIX, compile/static only, never executed here).
# - Embedded runtime assets live only in a private tmp source copy; nothing is
#   written into the tracked source tree and no binary/license is committed.
# - Templates are unsigned, overlay-free, GUI-subsystem PE32+ files. Signing
#   the final assembled EXE is a separate release gate.
# - --manifest-mode full writes the host-Hello fields (capabilities/source/
#   patches/artifacts) into engine-build.json. That requires the native worker
#   wincom manifest gate to accept and validate those fields; basic mode skips
#   them for pure-runtime tests only (host Hello rejects a basic manifest).
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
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

usage() {
  cat <<'EOF'
usage: native/sfx/build-sfx-host.sh [options]
  --arch amd64|arm64|both   architectures to build (default both)
  --work DIR                private work dir under <repo>/tmp (default tmp/windows-sfx-runtime/build)
  --commit SHA              exact source commit to archive (default: clean HEAD)
  --source-tree DIR         use an already-extracted exact source tree (local/WIP tests only)
  --amd64-origin KEY        source-built-amd64 (default) or official-msix-amd64
  --core-root DIR           staged pinned Core origins (default tmp/windows-sfx-runtime/wincore)
  --prepared-tree DIR       prepared upstream source tree with .mygozip-prepared (default tmp/native-engine-worker/src)
  --manifest-mode MODE      full (default; needs native worker manifest gate) or basic (pure-runtime tests only)
  --built-at TIMESTAMP      fixed builtAt fact (default: source commit time, else now)
  --app-version TEXT        createdBy.appVersion fact (default 0.1.0-dev)
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --arch) ARCHS="$2"; shift 2 ;;
    --work) WORK="$2"; shift 2 ;;
    --commit) COMMIT="$2"; shift 2 ;;
    --source-tree) SOURCE_TREE="$2"; shift 2 ;;
    --amd64-origin) AMD64_ORIGIN="$2"; shift 2 ;;
    --core-root) CORE_ROOT="$2"; shift 2 ;;
    --prepared-tree) PREPARED_TREE="$2"; shift 2 ;;
    --manifest-mode) MANIFEST_MODE="$2"; shift 2 ;;
    --built-at) BUILT_AT="$2"; shift 2 ;;
    --app-version) APP_VERSION="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "build-sfx-host: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$ARCHS" in
  both) ARCHS="amd64 arm64" ;;
  amd64|arm64) ;;
  *) echo "build-sfx-host: --arch must be amd64, arm64 or both" >&2; exit 2 ;;
esac
case "$MANIFEST_MODE" in
  full|basic) ;;
  *) echo "build-sfx-host: --manifest-mode must be full or basic" >&2; exit 2 ;;
esac

# The work dir must stay under tmp/: never write build assets into tracked paths.
mkdir -p "$ROOT/tmp" "$WORK"
REAL_ROOT=$(cd "$ROOT" && pwd -P)
REAL_WORK=$(cd "$WORK" && pwd -P)
case "$REAL_WORK/" in
  "$REAL_ROOT/tmp/"*) ;;
  *) echo "build-sfx-host: --work must be inside $ROOT/tmp" >&2; exit 2 ;;
esac
WORK="$REAL_WORK"

if [ -z "$CORE_ROOT" ]; then
  CORE_ROOT="$ROOT/tmp/windows-sfx-runtime/wincore"
fi
mkdir -p "$CORE_ROOT"
CORE_ROOT=$(cd "$CORE_ROOT" && pwd -P)

if [ ! -f "$CORE_ROOT/source-built/NanaZip.Core.dll" ] || [ ! -f "$CORE_ROOT/official/arm64/NanaZip.Core.dll" ]; then
  echo "== staging pinned Windows Core origins into $CORE_ROOT =="
  MYGOZIP_WINCOM_WORK="$CORE_ROOT" "$ROOT/native/scripts/fetch-windows-core.sh"
fi

# Resolve the exact source tree.
if [ -n "$SOURCE_TREE" ]; then
  SRC=$(cd "$SOURCE_TREE" && pwd -P)
  COMMIT="${COMMIT:-local-tree}"
  [ -d "$SRC/cmd/mygozip-sfx" ] || { echo "build-sfx-host: source tree lacks cmd/mygozip-sfx" >&2; exit 2; }
else
  if [ -z "$COMMIT" ]; then
    if [ -n "$(git -C "$ROOT" status --porcelain)" ]; then
      echo "build-sfx-host: working tree is dirty; commit first, pass --commit <sha>, or use --source-tree <dir>" >&2
      exit 2
    fi
    COMMIT=$(git -C "$ROOT" rev-parse HEAD)
  fi
  git -C "$ROOT" cat-file -e "$COMMIT^{commit}" 2>/dev/null || { echo "build-sfx-host: unknown commit $COMMIT" >&2; exit 2; }
  SRC="$WORK/src-$COMMIT"
  rm -rf "$SRC"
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

OUT="$WORK/templates"
mkdir -p "$OUT" "$WORK/bin"

echo "== building assemble-sfx helper from the exact source =="
( cd "$SRC" && GOWORK=off go build -trimpath -buildvcs=false -o "$WORK/bin/assemble-sfx" ./native/sfx/assemble-sfx )

dump_capabilities() {
  local mod="$1" out="$2" prefix="$3"
  rm -rf "$prefix"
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

# Build an x64 official module only to derive capabilities for the arm64
# compile/static manifest (the ARM64 worker is never executed here).
ensure_amd64_caps() {
  if [ -f "$OUT/caps-amd64.json" ]; then
    return 0
  fi
  local mod="$WORK/caps-module-amd64"
  rm -rf "$mod"
  mkdir -p "$mod/licenses"
  local src="$CORE_ROOT/official/x64"
  for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp "$src/$f" "$mod/$f"; done
  cp "$src"/licenses/* "$mod/licenses/"
  ( cd "$SRC/native/worker" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -o "$mod/engine-worker.exe" . )
  node "$SRC/native/scripts/write-windows-manifest.mjs" --module "$mod" --origin official-msix-amd64 --adapter-mode readWrite > "$OUT/manifest-caps-amd64.log"
  dump_capabilities "$mod" "$OUT/caps-amd64.json" "$WORK/wine-caps-amd64"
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

# The full manifest's source.fileCount must be the real prepared-tree count
# (same algorithm as native/scripts/write-build-manifest.mjs: regular files
# recursively, excluding .git). A missing or mismatched prepared tree is an
# error, never a fabricated 0.
if [ -z "$PREPARED_TREE" ]; then
  PREPARED_TREE="$ROOT/tmp/native-engine-worker/src"
fi
FILE_COUNT=0
if [ "$MANIFEST_MODE" = "full" ]; then
  [ -d "$PREPARED_TREE" ] || { echo "build-sfx-host: prepared source tree missing at $PREPARED_TREE; run native/scripts/fetch-sources.sh or pass --prepared-tree" >&2; exit 2; }
  [ -f "$PREPARED_TREE/.mygozip-prepared" ] || { echo "build-sfx-host: $PREPARED_TREE/.mygozip-prepared is missing" >&2; exit 2; }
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
  [ "$FILE_COUNT" -gt 0 ] || { echo "build-sfx-host: prepared tree has no files" >&2; exit 2; }
fi

: > "$OUT/entries.jsonl"
for arch in $ARCHS; do
  case "$arch" in
    amd64) origin="$AMD64_ORIGIN" ;;
    arm64) origin="official-msix-arm64" ;;
  esac
  MOD="$WORK/modules/$arch"
  rm -rf "$MOD"
  mkdir -p "$MOD/licenses"
  case "$origin" in
    source-built-amd64)
      src="$CORE_ROOT/source-built"
      [ -f "$src/NanaZip.Core.dll" ] || { echo "build-sfx-host: missing $src/NanaZip.Core.dll; run native/scripts/win-probe.sh or pass --core-root" >&2; exit 2; }
      cp "$src/NanaZip.Core.dll" "$MOD/NanaZip.Core.dll"
      cp "$src"/licenses/* "$MOD/licenses/"
      ;;
    official-msix-amd64)
      src="$CORE_ROOT/official/x64"
      for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp "$src/$f" "$MOD/$f"; done
      cp "$src"/licenses/* "$MOD/licenses/"
      ;;
    official-msix-arm64)
      src="$CORE_ROOT/official/arm64"
      for f in NanaZip.Core.dll NanaZip.Codecs.dll K7Base.dll; do cp "$src/$f" "$MOD/$f"; done
      cp "$src"/licenses/* "$MOD/licenses/"
      ;;
    *) echo "build-sfx-host: unsupported origin $origin" >&2; exit 2 ;;
  esac

  echo "== building Windows worker ($arch) from $COMMIT =="
  ( cd "$SRC/native/worker" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -buildvcs=false -o "$MOD/engine-worker.exe" . )
  python3 "$HERE/pe_check.py" --expect-arch "$arch" "$MOD/engine-worker.exe" > "$OUT/pe-worker-$arch.json"

  echo "== writing engine-build.json ($arch, $origin, $MANIFEST_MODE) =="
  node "$SRC/native/scripts/write-windows-manifest.mjs" --module "$MOD" --origin "$origin" --adapter-mode readWrite > "$OUT/manifest-$arch.log"

  if [ "$MANIFEST_MODE" = "full" ]; then
    if [ "$arch" = "amd64" ]; then
      dump_capabilities "$MOD" "$OUT/caps-amd64.json" "$WORK/wine-amd64"
    else
      ensure_amd64_caps
    fi
    merge_full_manifest "$MOD" "$arch" "$OUT/caps-amd64.json" "$FILE_COUNT"
    # Prove the built worker accepts the full manifest it will send at Hello.
    # Artifact keys are relative to filepath.Dir(moduleDir) with the module
    # directory's base name (runtime in the SFX layout), so run the worker from
    # a copy whose directory is named runtime.
    if [ "$arch" = "amd64" ]; then
      POST="$WORK/postmerge-$arch"
      rm -rf "$POST"
      mkdir -p "$POST"
      cp -R "$MOD" "$POST/runtime"
      dump_capabilities "$POST/runtime" "$OUT/caps-postmerge-amd64.json" "$WORK/wine-amd64-postmerge"
      python3 - "$OUT/caps-amd64.json" "$OUT/caps-postmerge-amd64.json" <<'PY'
import json, sys
a = json.load(open(sys.argv[1])); b = json.load(open(sys.argv[2]))
if a != b:
    raise SystemExit('capabilities changed after full manifest merge')
PY
    fi
  fi

  HOST="$WORK/host-src-$arch"
  rm -rf "$HOST"
  mkdir -p "$HOST"
  tar -C "$SRC" --exclude=.git -cf - . | tar -C "$HOST" -xf -
  rm -rf "$HOST/cmd/mygozip-sfx/assets/embed"
  mkdir -p "$HOST/cmd/mygozip-sfx/assets/embed"
  cp -R "$MOD"/. "$HOST/cmd/mygozip-sfx/assets/embed/"

  # Separate embedded license/notices tree. It is not part of the runtime
  # resource set or engine-build.json artifacts; the tracked project/third-party
  # texts are copied only into this private host source copy.
  NOTICES="$HOST/cmd/mygozip-sfx/assets/notices"
  rm -rf "$NOTICES"
  mkdir -p "$NOTICES/licenses"
  cp "$HOST/LICENSE" "$NOTICES/LICENSE"
  cp "$HOST/THIRD_PARTY_NOTICES.md" "$NOTICES/THIRD_PARTY_NOTICES.md"
  cp "$HOST/docs/legal/rebuilding.md" "$NOTICES/SOURCE_INSTRUCTIONS.md"
  cp "$HOST/native/licenses/README.md" "$NOTICES/licenses/README.md"
  cp "$HOST/native/licenses/manifest.json" "$NOTICES/licenses/manifest.json"
  cp "$HOST/native/licenses/texts/"* "$NOTICES/licenses/"
  cp "$HOST/native/windows/licenses/"* "$NOTICES/licenses/"
  python3 - "$NOTICES/NOTICES.txt" "$arch" "$origin" "$COMMIT" "$MANIFEST_MODE" <<'PY'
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
    '  - rebuild/source instructions: SOURCE_INSTRUCTIONS.md; license inventory:',
    '    licenses/README.md and licenses/manifest.json (texts under licenses/);',
    '  - this EXE does not bundle the upstream source archive; the corresponding-source',
    '    and rebuild steps are documented in SOURCE_INSTRUCTIONS.md.',
    '',
    'This host template: arch=%s origin=%s source=%s manifestMode=%s.' % (arch, origin, commit, mode),
    '',
    'The component inventory is an engineering record, not a legal opinion or',
    'compliance certification; operator/legal review remains a release gate.',
    '',
]
open(out, 'w').write('\n'.join(lines))
PY
  ( cd "$HOST" && GOWORK=off go test ./cmd/mygozip-sfx/assets ) > "$OUT/notices-test-$arch.log" 2>&1 || { echo "build-sfx-host: embedded notices test failed" >&2; cat "$OUT/notices-test-$arch.log" >&2; exit 2; }

  echo "== building SFX host template ($arch) =="
  ( cd "$HOST" && GOWORK=off CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags "-s -w -H=windowsgui" -o "$OUT/mygozip-sfx-$arch.exe" ./cmd/mygozip-sfx )
  python3 "$HERE/pe_check.py" --expect-arch "$arch" --expect-subsystem 2 --no-overlay --no-cert --no-nanazip-import "$OUT/mygozip-sfx-$arch.exe" > "$OUT/pe-host-$arch.json"
  # The host must embed the exact module metadata (not the source placeholder).
  python3 - "$OUT/mygozip-sfx-$arch.exe" "$MOD/engine-build.json" <<'PY'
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
if b'notices placeholder' in data:
    raise SystemExit('host template still embeds the notices placeholder')
PY
  "$WORK/bin/assemble-sfx" --describe --module "$MOD" --arch "$arch" > "$OUT/describe-$arch.json"

  python3 - "$OUT" "$arch" "$origin" "$APP_VERSION" "$COMMIT" "$MANIFEST_MODE" <<'PY' >> "$OUT/entries.jsonl"
import hashlib, json, os, sys
out, arch, origin, app_version, commit, mode = sys.argv[1:7]
path = os.path.join(out, 'mygozip-sfx-%s.exe' % arch)
data = open(path, 'rb').read()
desc = json.load(open(os.path.join(out, 'describe-%s.json' % arch)))
pe = json.load(open(os.path.join(out, 'pe-host-%s.json' % arch)))
if mode == 'full':
  caps_source = ('wine-amd64-live-dump-of-this-module' if arch == 'amd64'
                 else 'official-x64-live-dump-derived-expected-unverified')
  caps_executed = (arch == 'amd64')
else:
  caps_source = 'absent-basic-manifest'
  caps_executed = False
entry = {
  'arch': arch, 'file': os.path.basename(path), 'sha256': hashlib.sha256(data).hexdigest(),
  'bytes': len(data), 'origin': origin, 'engineBuildId': desc['engineBuildId'],
  'resources': desc['resources'], 'appVersion': app_version, 'sourceCommit': commit,
  'templateBuildId': 'mygozip-sfx-host-v1', 'subsystem': pe['subsystem'],
  'machine': pe['machineName'], 'overlayBytes': pe['overlayBytes'],
  'imports': pe['imports'], 'manifestMode': mode,
  'capabilitiesSource': caps_source,
  'capabilitiesExecutedOnTargetArch': caps_executed,
  'capabilitiesRealWindowsVerified': False,
}
print(json.dumps(entry, sort_keys=True))
PY
done

python3 - "$OUT" <<'PY'
import json, os, sys
out = sys.argv[1]
entries = [json.loads(line) for line in open(os.path.join(out, 'entries.jsonl')) if line.strip()]
doc = {
  'schema': 1,
  'note': 'Unsigned SFX host templates. Signing the final assembled EXE is a separate release gate; template-before-sign + append is forbidden.',
  'capabilitiesProvenance': 'amd64 capabilities are a live worker --dump-capabilities under Wine (simulation, not a real Windows machine). arm64 capabilities are derived from the official x64 MSIX dump as expected values; the arm64 worker is compile/static only and is never executed here. The runtime host compares live capabilities DeepEqual and fails closed; a formal arm64 release still requires a target dump and real-machine gate.',
  'templateBuildId': 'mygozip-sfx-host-v1',
  'templates': entries,
}
with open(os.path.join(out, 'templates.json'), 'w') as f:
  json.dump(doc, f, indent=2)
  f.write('\n')
print(json.dumps(doc, indent=2))
PY
echo "templates written under $OUT (private tmp; never commit binaries)"