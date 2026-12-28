#!/bin/sh
# Fetches the pinned NanaZip stable tag source and Mile.Mobility headers into
# tmp/native-engine-worker and applies native/patches. Re-running is safe; a
# marker makes an already prepared tree a no-op.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK="$ROOT/tmp/native-engine-worker"
SRC="$WORK/src"
DEPS="$WORK/deps"

NANAZIP_REPO="https://github.com/M2Team/NanaZip.git"
NANAZIP_TAG="7.0.1935.0"
NANAZIP_COMMIT="b41904d1c7d5ea8401af91b107f8f6c9411d3df5"
MILE_REPO="https://github.com/ProjectMile/Mile.Mobility.git"
MILE_COMMIT="e4f1c2eb60e902bfe5c8a4f0cbf492656018d3ce"

mkdir -p "$WORK" "$DEPS"

patch_hash=$(cat "$NATIVE"/patches/*.patch | shasum -a 256 | awk '{print $1}')
marker="commit=$NANAZIP_COMMIT
mile=$MILE_COMMIT
patches=$patch_hash"

if [ -f "$SRC/.mygozip-prepared" ] && [ "$(cat "$SRC/.mygozip-prepared")" = "$marker" ] \
   && [ -f "$SRC/NanaZip.Core/NanaZip.Core.vcxproj" ] \
   && [ -f "$DEPS/Mile.Mobility/Mile.Mobility/Mile.Mobility.Portable.Types.h" ]; then
    echo "sources ready: $SRC"
    exit 0
fi

fresh() {
    rm -rf "$1"
    mkdir -p "$1"
}

fetch_commit() {
    repo_url=$1
    commit=$2
    ref=$3
    dest=$4
    cache="$WORK/.fetch-cache-$$"
    fresh "$cache"
    git -C "$cache" init -q
    git -C "$cache" remote add origin "$repo_url"
    if [ -n "$ref" ]; then
        git -C "$cache" fetch -q --depth 1 origin "$ref"
    else
        git -C "$cache" fetch -q --depth 1 origin "$commit"
    fi
    git -C "$cache" checkout -q FETCH_HEAD
    actual=$(git -C "$cache" rev-parse HEAD)
    if [ "$actual" != "$commit" ]; then
        echo "fetch mismatch: wanted $commit, got $actual from $repo_url" >&2
        rm -rf "$cache"
        exit 1
    fi
    fresh "$dest"
    git -C "$cache" archive "$commit" | tar -x -C "$dest"
    rm -rf "$cache"
}

if [ -n "${NANAZIP_LOCAL_REPO:-}" ] && git -C "${NANAZIP_LOCAL_REPO}" cat-file -e "${NANAZIP_COMMIT}^{commit}" 2>/dev/null; then
    fresh "$SRC"
    git -C "${NANAZIP_LOCAL_REPO}" archive "$NANAZIP_COMMIT" | tar -x -C "$SRC"
else
    fetch_commit "$NANAZIP_REPO" "$NANAZIP_COMMIT" "refs/tags/$NANAZIP_TAG" "$SRC"
fi

git -C "$SRC" init -q
for p in "$NATIVE"/patches/*.patch; do
    git -C "$SRC" apply --check --whitespace=nowarn "$p"
    git -C "$SRC" apply --whitespace=nowarn "$p"
    echo "applied $(basename "$p")"
done
printf '%s' "$marker" > "$SRC/.mygozip-prepared"

if [ -f "$DEPS/Mile.Mobility/License.md" ] && [ -f "$DEPS/Mile.Mobility/Mile.Mobility/Mile.Mobility.Portable.Types.h" ] \
   && [ "$(cat "$DEPS/Mile.Mobility/.mygozip-prepared" 2>/dev/null || true)" = "commit=$MILE_COMMIT" ]; then
    :
else
    fetch_commit "$MILE_REPO" "$MILE_COMMIT" "" "$DEPS/Mile.Mobility"
    printf 'commit=%s' "$MILE_COMMIT" > "$DEPS/Mile.Mobility/.mygozip-prepared"
fi

echo "sources ready: $SRC"
