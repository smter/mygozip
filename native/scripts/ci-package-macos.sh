#!/bin/sh
# GitHub Actions entry point for the macOS arm64 release package from a clean
# checkout. Fetches the pinned network inputs, populates the Go module cache the
# license collector checks, installs the Node dependencies mygo.config.ts
# imports (bun.lock), then runs package-native.sh with --no-verify --no-inspector.
# Developer-local ad-hoc package only: no Developer ID, no notarization.
set -eu

SELF=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
ROOT=$(CDPATH= cd -- "$SELF/../.." && pwd)

case "$(uname -s):$(uname -m)" in
  Darwin:arm64) ;;
  *) echo "ci-package-macos: requires a darwin-arm64 host (got $(uname -s)/$(uname -m))" >&2; exit 1 ;;
esac

log() { printf '== %s\n' "$*"; }

SHA=${MYGOZIP_RELEASE_SHA:-}
[ -n "$SHA" ] || SHA=$(git -C "$ROOT" rev-parse HEAD)
SHA=$(git -C "$ROOT" rev-parse --verify "$SHA^{commit}") || { echo "ci-package-macos: not a commit: $SHA" >&2; exit 1; }
OUT=${MYGOZIP_PACKAGE_OUT:-$ROOT/tmp/volce-release-macos/out}
mkdir -p "$OUT"
OUT=$(CDPATH= cd -- "$OUT" && pwd)
JOBS=${JOBS:-8}
export JOBS

for c in git go node bun unzip curl shasum; do
  command -v "$c" >/dev/null 2>&1 || { echo "ci-package-macos: missing required command: $c" >&2; exit 1; }
done

log "fetching pinned release inputs"
sh "$SELF/fetch-release-deps.sh"

# The license collector verifies pinned Go module license texts in GOMODCACHE;
# download them before package-native.sh runs its collector check.
log "downloading Go modules"
( cd "$ROOT" && go mod download )
( cd "$ROOT/native/worker" && go mod download )

# mygo.config.ts imports defineConfig from mygo-cli, so the app build needs
# node_modules in the clean workspace. package-native.sh reuses a clean checkout
# at --sha; node_modules is gitignored and keeps that checkout clean.
WS="$OUT/workspace"
if [ ! -d "$WS/.git" ] || [ "$(git -C "$WS" rev-parse HEAD 2>/dev/null || true)" != "$SHA" ]; then
  rm -rf "$WS"
  mkdir -p "$WS"
  git clone -q --no-hardlinks --shared "$ROOT" "$WS"
  git -C "$WS" checkout -q --detach "$SHA"
fi
[ -z "$(git -C "$WS" status --porcelain)" ] || { echo "ci-package-macos: workspace has local changes: $WS" >&2; exit 1; }
log "installing Node dependencies in the clean workspace"
( cd "$WS" && bun install --frozen-lockfile )

log "packaging darwin-arm64 release from $SHA"
sh "$SELF/package-native.sh" --sha "$SHA" --repo "$ROOT" --out "$OUT" --reuse-workspace --no-verify --no-inspector

log "release package ready under $OUT/release"
ls -l "$OUT/release"
