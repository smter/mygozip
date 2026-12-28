#!/bin/sh
# Entry point for `make package-native`: builds a developer-local ad-hoc MyGoZip
# package from a clean checkout of the release commit.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
exec "$ROOT/native/scripts/package-native.sh" "$@"
