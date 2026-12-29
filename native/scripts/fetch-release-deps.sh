#!/bin/sh
# Fetches every pinned network input the macOS arm64 release packager needs
# from a clean checkout: the prepared NanaZip 7.0.1935.0 + Mile.Mobility source
# trees (native/scripts/fetch-sources.sh) and the two Mile NuGet packages used
# by the engine build and the license bundle. Official NuGet flat-container
# URLs only; each download is verified against the pinned SHA-256 before it is
# moved into place. Re-running is safe: verified files and extracted trees are
# reused. Everything lands under <repo>/tmp, which is gitignored.
set -eu

NATIVE=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
ROOT=$(CDPATH= cd -- "$NATIVE/.." && pwd)
WORK="$ROOT/tmp"

MILE_JSON_VERSION="1.0.1057"
MILE_HELPERS_VERSION="1.0.1485"
MILE_JSON_SHA="65102331b4dd23ac11ad47921fc535f93ee670013b06634e10662e14c3035d44"
MILE_HELPERS_SHA="6f9cb81a34346ff2d05394c4f67455adac0acd75aaf8d6852a3162a9a7160dd3"
NUGET_BASE="https://api.nuget.org/v3-flatcontainer"

NUPKG_DIR="$WORK/native-extended-codecs/packages"
EXTRA_DEPS="$WORK/extra-read-formats-hashers/deps"

sha256_file() { shasum -a 256 "$1" | awk '{print $1}'; }

# Prepared NanaZip + Mile.Mobility source trees (pinned commits and patches).
sh "$NATIVE/scripts/fetch-sources.sh"

mkdir -p "$NUPKG_DIR" "$EXTRA_DEPS"

# fetch_nupkg <file-name> <url> <sha256>; sets NUPKG_FRESH=1 when downloaded.
fetch_nupkg() {
    name=$1
    url=$2
    want=$3
    dest="$NUPKG_DIR/$name"
    NUPKG_FRESH=0
    if [ -f "$dest" ] && [ "$(sha256_file "$dest")" = "$want" ]; then
        echo "nupkg ready: $dest"
        return 0
    fi
    tmp="$dest.download.$$"
    rm -f "$tmp"
    echo "downloading $url"
    if ! curl -fsSL --retry 3 --retry-delay 2 -o "$tmp" "$url"; then
        rm -f "$tmp"
        echo "download failed: $url" >&2
        exit 1
    fi
    actual=$(sha256_file "$tmp")
    if [ "$actual" != "$want" ]; then
        rm -f "$tmp"
        echo "nupkg sha256 mismatch for $name: got $actual, want $want" >&2
        exit 1
    fi
    mv -f "$tmp" "$dest"
    NUPKG_FRESH=1
    echo "downloaded $name (sha256 $want)"
}

# extract_nupkg <nupkg> <dir> <nuspec-name>: unzip only when the extracted tree
# is missing or the nupkg was just re-downloaded.
extract_nupkg() {
    nupkg=$1
    dir=$2
    nuspec=$3
    if [ "$NUPKG_FRESH" != 1 ] && [ -f "$dir/$nuspec" ] && [ -f "$dir/License.md" ] && [ -d "$dir/Source" ]; then
        echo "extracted ready: $dir"
        return 0
    fi
    tmp="$dir.extract.$$"
    rm -rf "$tmp"
    mkdir -p "$tmp"
    unzip -q "$nupkg" -d "$tmp"
    rm -rf "$dir"
    mv "$tmp" "$dir"
    echo "extracted $nupkg -> $dir"
}

fetch_nupkg "mile.json.$MILE_JSON_VERSION.nupkg" \
    "$NUGET_BASE/mile.json/$MILE_JSON_VERSION/mile.json.$MILE_JSON_VERSION.nupkg" \
    "$MILE_JSON_SHA"
extract_nupkg "$NUPKG_DIR/mile.json.$MILE_JSON_VERSION.nupkg" \
    "$EXTRA_DEPS/mile.json.$MILE_JSON_VERSION" "Mile.Json.nuspec"

fetch_nupkg "mile.windows.helpers.$MILE_HELPERS_VERSION.nupkg" \
    "$NUGET_BASE/mile.windows.helpers/$MILE_HELPERS_VERSION/mile.windows.helpers.$MILE_HELPERS_VERSION.nupkg" \
    "$MILE_HELPERS_SHA"
extract_nupkg "$NUPKG_DIR/mile.windows.helpers.$MILE_HELPERS_VERSION.nupkg" \
    "$EXTRA_DEPS/mile.windows.helpers.$MILE_HELPERS_VERSION" "Mile.Windows.Helpers.nuspec"

echo "release deps ready: $WORK"
