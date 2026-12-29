#!/usr/bin/env bash
# Create small real 7z fixtures for the env-gated SFX Wine extraction test.
# Output goes to a private tmp directory (never committed). Requires 7zz.
set -euo pipefail

OUT=${1:-}
SEVENZ=${SEVENZ:-7zz}
if [ -z "$OUT" ]; then
  echo "usage: native/sfx/make-sfx-fixtures.sh <private-output-dir>" >&2
  exit 2
fi
case "$OUT" in
  /*) ;;
  *) OUT="$(pwd)/$OUT" ;;
esac
rm -rf "$OUT"
mkdir -p "$OUT/src/single" "$OUT/src/tree/sub" "$OUT/src/multi" "$OUT/src/data" "$OUT/src/enc/secret" "$OUT/src/empty" "$OUT/src/unicode/中文"
printf 'hello sfx\n' > "$OUT/src/single/hello.txt"
printf 'tree a\n' > "$OUT/src/tree/a.txt"
printf 'tree b\n' > "$OUT/src/tree/sub/b.txt"
printf 'top one\n' > "$OUT/src/multi/top1.txt"
printf 'top two\n' > "$OUT/src/multi/top2.txt"
printf 'method data 0123456789\n' > "$OUT/src/data/data.txt"
printf 'secret inside\n' > "$OUT/src/enc/secret/inside.txt"
printf 'unicode content\n' > "$OUT/src/unicode/中文/说明.txt"

# The real test password; it is a fixture only and is never written to temp.
PASS='Sfx-Real-Pass-42!'

( cd "$OUT/src/single" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/single.7z" hello.txt >/dev/null )
( cd "$OUT/src" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/dir.7z" tree >/dev/null )
( cd "$OUT/src/multi" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/multi.7z" top1.txt top2.txt >/dev/null )
( cd "$OUT/src/unicode" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/unicode.7z" 中文 >/dev/null )
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=Copy "$OUT/copy.7z" data.txt >/dev/null )
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=LZMA "$OUT/lzma.7z" data.txt >/dev/null )
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/lzma2.7z" data.txt >/dev/null )
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=PPMd "$OUT/ppmd.7z" data.txt >/dev/null )
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=BZip2 "$OUT/bzip2.7z" data.txt >/dev/null )
( cd "$OUT/src/enc" && "$SEVENZ" a -t7z -m0=LZMA2 -mhe=on -p"$PASS" "$OUT/encrypted.7z" secret >/dev/null )
# 7-Zip adds the current directory when no file is named, so use an empty cwd.
( cd "$OUT/src/empty" && "$SEVENZ" a -t7z "$OUT/empty.7z" >/dev/null )
# Superscript device name (COM¹) must be rejected by the Windows-name superset.
printf 'unsafe name\n' > "$OUT/src/data/COM¹.txt"
( cd "$OUT/src/data" && "$SEVENZ" a -t7z -m0=LZMA2 "$OUT/unsafe-name.7z" 'COM¹.txt' >/dev/null )
# Truncated archive: valid 7z signature but unreadable body.
head -c 40 "$OUT/single.7z" > "$OUT/corrupt.7z"
printf '%s' "$PASS" > "$OUT/password.txt"
printf 'fixtures written under %s\n' "$OUT"
for f in "$OUT"/*.7z; do printf '  %-16s %s bytes\n' "$(basename "$f")" "$(wc -c < "$f" | tr -d ' ')"; done
