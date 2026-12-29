#!/usr/bin/env bash
# Tiny-fixture probes for native/sfx/build-sfx-host.sh.
#
# No full template build, no network, no Wine, no user payload: this script
# sources the builder's helper functions (MYGOZIP_SFX_BUILD_LIB_ONLY=1) and
# checks labels, safe --source-tree copying (inside/outside work, same/alias,
# shell-metachar paths, exclusions without source writes), fresh-work policy
# (pre-existing/marked/replaced/symlinked work contents are refused, never
# reused or deleted; 191 counterexamples), publish-sfx.py dirfd publish/cleanup
# (planted publish parents/targets refused, unknown/replaced entries kept,
# residual run dir kept), failure/INT/TERM residual semantics, notices/docs
# content, and the unchanged runtime/worker full-manifest schema.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../.." && pwd)

# All test scratch stays under the repository tmp/ (override for a private run).
BASE="${MYGOZIP_SFX_TEST_BASE:-$ROOT/tmp/windows-sfx-runtime/test-build-sfx-host}"
# Resolve the shared module cache BEFORE overriding HOME: `go env` in this repo
# would otherwise auto-select/download the Go 1.27.3 toolchain into the private
# HOME. The fixture tests only use the shared read-only cache.
GOMC=$(go env GOMODCACHE 2>/dev/null || true)
GO_REAL=$(command -v go 2>/dev/null || true)
chmod -R u+w -- "$BASE" 2>/dev/null || true
rm -rf -- "$BASE"
mkdir -p "$BASE" "$BASE/home" "$BASE/tmp" "$BASE/gocache"
export HOME="$BASE/home" TMPDIR="$BASE/tmp" GOCACHE="$BASE/gocache" GOWORK=off
export GOMODCACHE="$GOMC"
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local

PASS=0
FAIL=0
pass() { PASS=$((PASS + 1)); echo "ok: $*"; }
fail() { FAIL=$((FAIL + 1)); echo "FAIL: $*" >&2; }
check() { local desc="$1"; shift; if "$@"; then pass "$desc"; else fail "$desc"; fi; }
expect_fail() { local desc="$1"; shift; if "$@" >/dev/null 2>&1; then fail "$desc (unexpected success)"; else pass "$desc"; fi; }
has_text() { local desc="$1" file="$2" text="$3"; if grep -qF -- "$text" "$file"; then pass "$desc"; else fail "$desc (missing: $text)"; fi; }

echo '== syntax =='
check 'builder bash -n' bash -n "$HERE/build-sfx-host.sh"
check 'test script bash -n' bash -n "$HERE/test-build-sfx-host.sh"

echo '== builder library probe =='
MYGOZIP_SFX_BUILD_LIB_ONLY=1 source "$HERE/build-sfx-host.sh"

echo '== capability provenance labels =='
check 'both source-built amd64 -> source-built-derived expected/unverified' test "$(caps_source_label 'this-build-amd64-module:source-built-amd64')" = 'source-built-amd64-live-dump-derived-expected-unverified'
check 'both official-msix amd64 -> official-msix-derived expected/unverified' test "$(caps_source_label 'this-build-amd64-module:official-msix-amd64')" = 'official-msix-amd64-live-dump-derived-expected-unverified'
check 'arm64-only official x64 -> official-derived expected/unverified' test "$(caps_source_label 'official-x64-msix-module')" = 'official-x64-live-dump-derived-expected-unverified'
check 'input origin source-built-amd64' test "$(caps_input_origin 'this-build-amd64-module:source-built-amd64')" = 'source-built-amd64'
check 'input origin official-msix-amd64' test "$(caps_input_origin 'this-build-amd64-module:official-msix-amd64')" = 'official-msix-amd64'
check 'input origin official-msix-x64' test "$(caps_input_origin 'official-x64-msix-module')" = 'official-msix-x64'
expect_fail 'unknown caps label token rejected' caps_source_label 'bogus'
expect_fail 'unknown caps origin token rejected' caps_input_origin 'bogus'

echo '== builder CLI help/validation =='
if "$HERE/build-sfx-host.sh" --help > "$BASE/help.txt" 2>&1; then pass 'help exits 0'; else fail 'help exits 0'; fi
for s in --arch --commit --source-tree --work --core-root --prepared-tree --manifest-mode 'sfx-rebuilding.md'; do
  has_text "help mentions $s" "$BASE/help.txt" "$s"
done
expect_fail 'unknown argument rejected' "$HERE/build-sfx-host.sh" --definitely-not-an-option

make_fixture() {
  local d="$1"
  mkdir -p "$d/cmd/mygozip-sfx/assets/embed" "$d/cmd/mygozip-sfx/assets/notices" \
    "$d/internal/sfxruntime" "$d/internal/enginehost" "$d/internal/foo/tmp" \
    "$d/docs/legal" "$d/native/licenses/texts" "$d/native/windows/licenses" \
    "$d/tmp" "$d/.scratch" "$d/.git" "$d/node_modules" "$d/dist" "$d/.cache" \
    "$d/fixtures" "$d/sub/.git" "$d/src"
  printf 'module fixture\n\ngo 1.26\n' > "$d/go.mod"
  mkdir -p "$d/native/sfx/assemble-sfx"
  printf 'package main\n\nfunc main() {}\n' > "$d/native/sfx/assemble-sfx/main.go"
  printf 'license\n' > "$d/LICENSE"
  printf 'notices\n' > "$d/THIRD_PARTY_NOTICES.md"
  printf 'sfx guide\n' > "$d/docs/legal/sfx-rebuilding.md"
  printf 'mac guide\n' > "$d/docs/legal/rebuilding.md"
  printf 'readme\n' > "$d/native/licenses/README.md"
  printf '{}\n' > "$d/native/licenses/manifest.json"
  printf 'text\n' > "$d/native/licenses/texts/Go-1.27.3-LICENSE.txt"
  printf 'text\n' > "$d/native/licenses/texts/LGPL-2.1.txt"
  printf 'text\n' > "$d/native/windows/licenses/NanaZip-License.md"
  printf 'main\n' > "$d/cmd/mygozip-sfx/main_windows.go"
  printf 'placeholder\n' > "$d/cmd/mygozip-sfx/assets/embed/PLACEHOLDER"
  printf 'placeholder\n' > "$d/cmd/mygozip-sfx/assets/notices/PLACEHOLDER"
  printf 'x\n' > "$d/internal/sfxruntime/x.go"
  printf 'x\n' > "$d/internal/enginehost/x.go"
  printf 'keep\n' > "$d/internal/foo/tmp/keep.go"
  printf 'x\n' > "$d/src/main.go"
  printf 'secret\n' > "$d/tmp/secret.txt"
  printf 'ticket\n' > "$d/.scratch/ticket.md"
  printf 'git\n' > "$d/.git/config"
  printf 'node\n' > "$d/node_modules/x.js"
  printf 'dist\n' > "$d/dist/app.js"
  printf 'cache\n' > "$d/.cache/c"
  printf 'payload\n' > "$d/fixtures/payload.7z"
  printf 'payload\n' > "$d/src/user.zip"
  printf 'payload\n' > "$d/src/user.exe"
  printf 'SECRET=1\n' > "$d/.env"
  printf 'key\n' > "$d/docs/legal/private.key"
  printf 'git\n' > "$d/sub/.git/config"
  ln -s "$d/src/main.go" "$d/src/link.go"
}

snapshot() {
  local d="$1" ex="${2:-}"
  if [ -n "$ex" ]; then
    ( cd "$d" && find . -type f ! -path "./$ex/*" -exec shasum -a 256 {} + | LC_ALL=C sort )
  else
    ( cd "$d" && find . -type f -exec shasum -a 256 {} + | LC_ALL=C sort )
  fi
}

# snapshot_meta records names, file type, mtime and size (does not follow
# symlinks); used to prove refused work/external dirs are untouched.
snapshot_meta() {
  local d="$1"
  ( cd "$d" && find . -exec stat -f '%N|%HT|%m|%z' {} + | LC_ALL=C sort )
}

echo '== source copy: work outside the source root =='
FX="$BASE/fx-out"
make_fixture "$FX"
before=$(snapshot "$FX")
if copy_source_tree "$FX" "$BASE/host-out" "$BASE/work-out" > "$BASE/copy-out.log" 2>&1; then pass 'copy outside work'; else fail 'copy outside work'; cat "$BASE/copy-out.log" >&2; fi
check 'source unchanged (outside work)' test "$before" = "$(snapshot "$FX")"
check 'excluded top-level tmp' test ! -e "$BASE/host-out/tmp/secret.txt"
check 'excluded .scratch' test ! -e "$BASE/host-out/.scratch/ticket.md"
check 'excluded .git' test ! -e "$BASE/host-out/.git/config"
check 'excluded node_modules' test ! -e "$BASE/host-out/node_modules/x.js"
check 'excluded dist' test ! -e "$BASE/host-out/dist/app.js"
check 'excluded .cache' test ! -e "$BASE/host-out/.cache/c"
check 'excluded payload .7z' test ! -e "$BASE/host-out/fixtures/payload.7z"
check 'excluded payload .zip' test ! -e "$BASE/host-out/src/user.zip"
check 'excluded .exe' test ! -e "$BASE/host-out/src/user.exe"
check 'excluded .env' test ! -e "$BASE/host-out/.env"
check 'excluded .key' test ! -e "$BASE/host-out/docs/legal/private.key"
check 'excluded nested .git' test ! -e "$BASE/host-out/sub/.git/config"
check 'excluded symlink' test ! -e "$BASE/host-out/src/link.go"
check 'kept nested tmp' test -f "$BASE/host-out/internal/foo/tmp/keep.go"
check 'kept required cmd' test -f "$BASE/host-out/cmd/mygozip-sfx/main_windows.go"
check 'kept required sfx guide' test -f "$BASE/host-out/docs/legal/sfx-rebuilding.md"

echo '== source copy: work inside the source root (no recursion) =='
FX2="$BASE/fx-in"
make_fixture "$FX2"
before2=$(snapshot "$FX2" work)
if copy_source_tree "$FX2" "$FX2/work/host-src" "$FX2/work" > "$BASE/copy-in.log" 2>&1; then pass 'copy inside work'; else fail 'copy inside work'; cat "$BASE/copy-in.log" >&2; fi
check 'source unchanged (inside work)' test "$before2" = "$(snapshot "$FX2" work)"
check 'no recursive work dir in host copy' test ! -e "$FX2/work/host-src/work"
check 'no nested host-src' test ! -e "$FX2/work/host-src/host-src"
check 'inside work kept required cmd' test -f "$FX2/work/host-src/cmd/mygozip-sfx/main_windows.go"
check 'inside work excluded top-level tmp' test ! -e "$FX2/work/host-src/tmp/secret.txt"
check 'inside work excluded payload' test ! -e "$FX2/work/host-src/fixtures/payload.7z"
if [ -n "$(find "$FX2/work/host-src" -mindepth 1 -name 'host-src*' -print -quit)" ]; then fail 'host copy contains nested host-src'; else pass 'host copy contains no nested host-src'; fi

echo '== same/alias rejection =='
WORKDIR="$BASE/work-same"
mkdir -p "$WORKDIR"
ln -s "$WORKDIR" "$BASE/work-alias"
expect_fail 'resolve_source rejects same source/work' bash -c 'SOURCE_TREE="$1" WORK="$1" resolve_source' _ "$WORKDIR"
expect_fail 'resolve_source rejects symlink alias source/work' bash -c 'SOURCE_TREE="$1" WORK="$2" resolve_source' _ "$BASE/work-alias" "$WORKDIR"
expect_fail 'copy_source_tree rejects same src/work' bash -c 'copy_source_tree "$1" "$2" "$1"' _ "$WORKDIR" "$BASE/host-same"
expect_fail 'CLI rejects same source/work before build' "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$WORKDIR" --work "$WORKDIR"
expect_fail 'CLI rejects symlink alias source/work before build' "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$BASE/work-alias" --work "$WORKDIR"

echo '== shell-metacharacter paths (no injection) =='
WEIRD_NAME='src space $(touch PWNED) ; & `touch PWNED2` "dq"'
WEIRD="$BASE/$WEIRD_NAME"
make_fixture "$WEIRD"
beforeW=$(snapshot "$WEIRD")
if copy_source_tree "$WEIRD" "$BASE/weird host out" "$BASE/weird work" > "$BASE/copy-weird.log" 2>&1; then pass 'weird path copy'; else fail 'weird path copy'; cat "$BASE/copy-weird.log" >&2; fi
check 'weird source unchanged' test "$beforeW" = "$(snapshot "$WEIRD")"
check 'weird host copy kept required' test -f "$BASE/weird host out/cmd/mygozip-sfx/main_windows.go"
check 'no PWNED file in base' test ! -e "$BASE/PWNED"
check 'no PWNED2 file in base' test ! -e "$BASE/PWNED2"
check 'no PWNED file in cwd' test ! -e PWNED
check 'no PWNED2 file in cwd' test ! -e PWNED2
if ( SOURCE_TREE="$WEIRD" WORK="$BASE/weird-resolve" resolve_source ) >/dev/null 2>&1; then pass 'resolve_source weird path'; else fail 'resolve_source weird path'; fi

echo '== missing required input fails, source untouched =='
FXM="$BASE/fx-missing"
make_fixture "$FXM"
rm -f "$FXM/docs/legal/sfx-rebuilding.md"
beforeM=$(snapshot "$FXM")
expect_fail 'copy fails when SFX guide is missing' bash -c 'copy_source_tree "$1" "$2" "$3"' _ "$FXM" "$BASE/host-missing" "$BASE/work-missing"
check 'source unchanged after failed copy' test "$beforeM" = "$(snapshot "$FXM")"
expect_fail 'CLI fails when source tree lacks cmd/mygozip-sfx' bash -c 'mkdir -p "$1/empty"; "$2" --arch amd64 --source-tree "$1/empty" --work "$3"' _ "$BASE" "$HERE/build-sfx-host.sh" "$BASE/cli-empty-work"

echo '== fresh-work policy: helper checks =='
FW0="$BASE/fresh-absent"
if ( WORK="$FW0"; normalize_work; require_fresh_work ) >/dev/null 2>&1; then pass 'absent work accepted and created'; else fail 'absent work accepted and created'; fi
check 'absent work dir created' test -d "$FW0"
FW1="$BASE/fresh-empty"; mkdir -p "$FW1"
if ( WORK="$FW1"; normalize_work; require_fresh_work ) >/dev/null 2>&1; then pass 'empty work accepted'; else fail 'empty work accepted'; fi
FW2="$BASE/fresh-nonempty"; mkdir -p "$FW2/templates"; printf 'user\n' > "$FW2/templates/user.txt"
if ( WORK="$FW2"; normalize_work; require_fresh_work ) >/dev/null 2>&1; then fail 'non-empty work refused'; else pass 'non-empty work refused'; fi
check 'non-empty work content kept' test -f "$FW2/templates/user.txt"
FW3="$BASE/fresh-link-target"; mkdir -p "$FW3"; ln -s "$FW3" "$BASE/fresh-link"
if ( WORK="$BASE/fresh-link"; normalize_work; require_fresh_work ) >/dev/null 2>&1; then fail 'symlink work refused'; else pass 'symlink work refused'; fi
printf 'x\n' > "$BASE/fresh-file"
if ( WORK="$BASE/fresh-file"; normalize_work; require_fresh_work ) >/dev/null 2>&1; then fail 'file work refused'; else pass 'file work refused'; fi
OUTSIDE="$ROOT/outside-tmp-work-probe"
if ( WORK="$OUTSIDE"; normalize_work ) >/dev/null 2>&1; then fail 'work outside tmp refused'; else pass 'work outside tmp refused'; fi
check 'outside-tmp work not created' test ! -e "$OUTSIDE"

echo '== 191 counterexamples: fresh-work refusal keeps existing/external data =='
# (1) marked work/templates replaced by a foreign real dir with user data: old 390
# accepted and wrote into it; new must refuse before any fetch/build.
OW1="$BASE/old1-templates"; mkdir -p "$OW1/templates"
printf 'user-file\n' > "$OW1/templates/user.txt"
printf 'templates\nmodules\nbin\n' > "$OW1/.sfx-build-generated"
snap1=$(snapshot "$OW1"); meta1=$(snapshot_meta "$OW1")
if "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$FX" --work "$OW1" > "$BASE/old1.log" 2>&1; then fail 'replaced marked templates dir refused'; else pass 'replaced marked templates dir refused'; fi
check 'replaced marked templates: content unchanged' test "$snap1" = "$(snapshot "$OW1")"
check 'replaced marked templates: mtime/layout unchanged' test "$meta1" = "$(snapshot_meta "$OW1")"
check 'replaced marked templates: user file kept' test -f "$OW1/templates/user.txt"
check 'replaced marked templates: refusal says not fresh' grep -q 'not fresh' "$BASE/old1.log"
check 'replaced marked templates: no run dir created' bash -c '! ls -d "$1"/.run.* >/dev/null 2>&1' _ "$OW1"
# (2) marked templates/modules replaced by symlinks to external keep dirs: old 390
# wrote external templates and rm -rf deleted external modules/amd64/keep.txt.
OW2="$BASE/old2-symlink"; EXT2="$BASE/old2-external"
mkdir -p "$OW2" "$EXT2/templates" "$EXT2/modules/amd64"
printf 'external-templates\n' > "$EXT2/templates/keep.txt"
printf 'external-module\n' > "$EXT2/modules/amd64/keep.txt"
ln -s "$EXT2/templates" "$OW2/templates"
ln -s "$EXT2/modules" "$OW2/modules"
printf 'templates\nmodules\nmodules/amd64\n' > "$OW2/.sfx-build-generated"
ext2_snap=$(snapshot "$EXT2"); ext2_meta=$(snapshot_meta "$EXT2")
if "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$FX" --work "$OW2" > "$BASE/old2.log" 2>&1; then fail 'symlinked templates/modules refused'; else pass 'symlinked templates/modules refused'; fi
check 'symlinked work: external content unchanged' test "$ext2_snap" = "$(snapshot "$EXT2")"
check 'symlinked work: external mtime/layout unchanged' test "$ext2_meta" = "$(snapshot_meta "$EXT2")"
check 'symlinked work: external keep.txt kept' test -f "$EXT2/modules/amd64/keep.txt"
check 'symlinked work: symlink entries untouched' test -L "$OW2/templates" -a -L "$OW2/modules"
check 'symlinked work: no run dir created' bash -c '! ls -d "$1"/.run.* >/dev/null 2>&1' _ "$OW2"
# (3) foreign work/src-<commit>: old 390 unconditionally rm -rf'd it; new refuses.
HEAD_SHA=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || true)
check 'git HEAD available for src-<commit> probe' test -n "$HEAD_SHA"
if [ -n "$HEAD_SHA" ]; then
  OW3="$BASE/old3-src"; mkdir -p "$OW3/src-$HEAD_SHA"
  printf 'foreign-src\n' > "$OW3/src-$HEAD_SHA/keep.txt"
  snap3=$(snapshot_meta "$OW3")
  if "$HERE/build-sfx-host.sh" --arch amd64 --commit "$HEAD_SHA" --work "$OW3" > "$BASE/old3.log" 2>&1; then fail 'foreign work/src-<commit> refused'; else pass 'foreign work/src-<commit> refused'; fi
  check 'foreign work/src-<commit> kept' test -f "$OW3/src-$HEAD_SHA/keep.txt"
  check 'foreign work/src-<commit> unchanged' test "$snap3" = "$(snapshot_meta "$OW3")"
  check 'foreign work/src-<commit> refusal says not fresh' grep -q 'not fresh' "$BASE/old3.log"
fi

echo '== git-mode source lives in the private run dir (no work/src-<commit>) =='
if [ -n "$HEAD_SHA" ]; then
  RW="$BASE/resolve-run-work"; mkdir -p "$RW/.run.test"
  if ( WORK="$RW"; RUN_DIR="$RW/.run.test"; COMMIT="$HEAD_SHA"; SOURCE_TREE=""; BUILT_AT=""; resolve_source ) > "$BASE/resolve-git.log" 2>&1; then pass 'git-mode resolve_source'; else fail 'git-mode resolve_source'; fi
  check 'git-mode source extracted under .run.*' test -f "$RW/.run.test/src-$HEAD_SHA/go.mod"
  check 'git-mode no work/src-<commit>' test ! -e "$RW/src-$HEAD_SHA"
fi

echo '== publish-sfx.py: dirfd publish, planted parents refused, cleanup identity =='
PUB="$HERE/publish-sfx.py"
check 'publish helper compiles' python3 -c 'import sys; compile(open(sys.argv[1], "rb").read(), sys.argv[1], "exec")' "$PUB"
make_pub_run() {
  local run="$1" arch="${2:-amd64}"
  rm -rf "$run"; mkdir -p "$run/out" "$run/modules/$arch/licenses" "$run/bin"
  printf '{"schema":1}\n' > "$run/out/templates.json"
  printf 'entries\n' > "$run/out/entries.jsonl"
  printf 'exe-bytes\n' > "$run/out/mygozip-sfx-$arch.exe"
  printf '{"origin":"x"}\n' > "$run/modules/$arch/engine-build.json"
  printf 'worker-bytes\n' > "$run/modules/$arch/engine-worker.exe"
  printf 'license-text\n' > "$run/modules/$arch/licenses/Go.txt"
  printf '#!/bin/sh\necho assemble\n' > "$run/bin/assemble-sfx"; chmod +x "$run/bin/assemble-sfx"
}

# P1: normal publish + journal + normal cleanup
PW1="$BASE/pub-work1"; rm -rf "$PW1"; mkdir -p "$PW1"
PR1="$PW1/.run.pub1"; make_pub_run "$PR1" amd64
WID1=$(file_id "$PW1"); RID1=$(file_id "$PR1")
if python3 "$PUB" publish --work "$PW1" --work-id "$WID1" --run "$PR1" --run-id "$RID1" --archs amd64 > "$BASE/pub1.log" 2>&1; then pass 'publish normal exit 0'; else fail 'publish normal exit 0'; cat "$BASE/pub1.log" >&2; fi
check 'publish created templates/templates.json' cmp -s "$PR1/out/templates.json" "$PW1/templates/templates.json"
check 'publish created template exe' cmp -s "$PR1/out/mygozip-sfx-amd64.exe" "$PW1/templates/mygozip-sfx-amd64.exe"
check 'publish created module engine-build' cmp -s "$PR1/modules/amd64/engine-build.json" "$PW1/modules/amd64/engine-build.json"
check 'publish created module licenses' cmp -s "$PR1/modules/amd64/licenses/Go.txt" "$PW1/modules/amd64/licenses/Go.txt"
check 'publish created bin/assemble-sfx' cmp -s "$PR1/bin/assemble-sfx" "$PW1/bin/assemble-sfx"
check 'publish bin/assemble-sfx is executable' test -x "$PW1/bin/assemble-sfx"
check 'publish journal records dirs and files' bash -c '[ "$(grep -c "\"kind\": \"dir\"" "$1")" -ge 5 ] && [ "$(grep -c "\"kind\": \"file\"" "$1")" -ge 6 ]' _ "$PR1/publish-journal.jsonl"
check 'publish journal records dev/ino identity' grep -q '"dev":' "$PR1/publish-journal.jsonl"
if python3 "$PUB" cleanup --work "$PW1" --work-id "$WID1" --run "$PR1" --run-id "$RID1" > "$BASE/pub1-clean.log" 2>&1; then pass 'cleanup normal exit 0'; else fail 'cleanup normal exit 0'; fi
check 'cleanup normal removes templates' test ! -e "$PW1/templates"
check 'cleanup normal removes modules' test ! -e "$PW1/modules"
check 'cleanup normal removes bin' test ! -e "$PW1/bin"
check 'cleanup normal leaves only the run dir in work' bash -c '[ "$(ls -A "$1" | wc -l | tr -d " ")" -eq 1 ] && ls -A "$1" | grep -q "^\\.run\\.pub1$"' _ "$PW1"
check 'cleanup keeps run dir and journal' test -f "$PR1/publish-journal.jsonl"

# P2: planted publish parents (symlink to external keep dir) are refused
for parent in templates modules bin; do
  PW2="$BASE/pub-plant-$parent"; EXT2P="$BASE/pub-plant-$parent-ext"
  rm -rf "$PW2" "$EXT2P"; mkdir -p "$PW2" "$EXT2P"; printf 'external-keep\n' > "$EXT2P/keep.txt"
  ln -s "$EXT2P" "$PW2/$parent"
  PR2="$PW2/.run.p"; make_pub_run "$PR2" amd64
  WID2=$(file_id "$PW2"); RID2=$(file_id "$PR2")
  ext2_meta=$(snapshot_meta "$EXT2P"); ext2_hash=$(snapshot "$EXT2P")
  if python3 "$PUB" publish --work "$PW2" --work-id "$WID2" --run "$PR2" --run-id "$RID2" --archs amd64 > "$BASE/pub-plant-$parent.log" 2>&1; then fail "publish refuses planted $parent symlink"; else pass "publish refuses planted $parent symlink"; fi
  check "planted $parent: external content unchanged" test "$ext2_hash" = "$(snapshot "$EXT2P")"
  check "planted $parent: external meta unchanged" test "$ext2_meta" = "$(snapshot_meta "$EXT2P")"
  check "planted $parent: symlink kept" test -L "$PW2/$parent"
  check "planted $parent: refusal mentions already exists" grep -q 'already exists' "$BASE/pub-plant-$parent.log"
  check "planted $parent: no journal created" test ! -e "$PR2/publish-journal.jsonl"
  check "planted $parent: no other publish dir created" bash -c 'for p in templates modules bin; do [ "$p" = "$1" ] && continue; [ ! -e "$2/$p" ] || exit 1; done' _ "$parent" "$PW2"
done

# P2b: planted real templates dir with user data is refused and kept
PW3="$BASE/pub-plant-real"; rm -rf "$PW3"; mkdir -p "$PW3/templates"; printf 'user-file\n' > "$PW3/templates/user.txt"
PR3="$PW3/.run.p"; make_pub_run "$PR3" amd64
WID3=$(file_id "$PW3"); RID3=$(file_id "$PR3"); snap3p=$(snapshot_meta "$PW3")
if python3 "$PUB" publish --work "$PW3" --work-id "$WID3" --run "$PR3" --run-id "$RID3" --archs amd64 > "$BASE/pub-plant-real.log" 2>&1; then fail 'publish refuses planted real templates dir'; else pass 'publish refuses planted real templates dir'; fi
check 'planted real templates: work unchanged' test "$snap3p" = "$(snapshot_meta "$PW3")"
check 'planted real templates: user file kept' test -f "$PW3/templates/user.txt"

# P3: work/run identity mismatch and symlink work path are refused
PW4="$BASE/pub-idmismatch"; rm -rf "$PW4"; mkdir -p "$PW4"; PR4="$PW4/.run.p"; make_pub_run "$PR4" amd64
WID4=$(file_id "$PW4"); RID4=$(file_id "$PR4")
expect_fail 'publish refuses wrong work-id' python3 "$PUB" publish --work "$PW4" --work-id 0:0 --run "$PR4" --run-id "$RID4" --archs amd64
check 'wrong work-id: nothing published' test ! -e "$PW4/templates"
expect_fail 'publish refuses wrong run-id' python3 "$PUB" publish --work "$PW4" --work-id "$WID4" --run "$PR4" --run-id 0:0 --archs amd64
check 'wrong run-id: nothing published' test ! -e "$PW4/templates"
PW5="$BASE/pub-worklink"; PW5T="$BASE/pub-worklink-target"; rm -rf "$PW5" "$PW5T"; mkdir -p "$PW5T"
PR5="$PW5T/.run.p"; make_pub_run "$PR5" amd64; ln -s "$PW5T" "$PW5"
RID5=$(file_id "$PR5")
expect_fail 'publish refuses symlink work path' python3 "$PUB" publish --work "$PW5" --work-id "$(file_id "$PW5T")" --run "$PR5" --run-id "$RID5" --archs amd64
check 'symlink work: nothing published in target' bash -c '[ ! -e "$1/templates" ] && [ ! -e "$1/modules" ] && [ ! -e "$1/bin" ]' _ "$PW5T"

# P4: cleanup keeps unknown/replaced entries, removes only identity-matched own files
PW6="$BASE/pub-cleanup-mixed"; rm -rf "$PW6"; mkdir -p "$PW6"; PR6="$PW6/.run.p"; make_pub_run "$PR6" amd64
WID6=$(file_id "$PW6"); RID6=$(file_id "$PR6")
python3 "$PUB" publish --work "$PW6" --work-id "$WID6" --run "$PR6" --run-id "$RID6" --archs amd64 > /dev/null 2>&1 || fail 'mixed publish'
printf 'user-unknown\n' > "$PW6/templates/user.txt"
rm -f "$PW6/templates/templates.json"; printf 'replaced-template\n' > "$PW6/templates/templates.json"
EXT6="$BASE/pub-cleanup-ext"; rm -rf "$EXT6"; mkdir -p "$EXT6"; printf 'external-target\n' > "$EXT6/target.json"
rm -f "$PW6/modules/amd64/engine-build.json"; ln -s "$EXT6/target.json" "$PW6/modules/amd64/engine-build.json"
ext6_meta=$(snapshot_meta "$EXT6"); ext6_hash=$(snapshot "$EXT6")
python3 "$PUB" cleanup --work "$PW6" --work-id "$WID6" --run "$PR6" --run-id "$RID6" > "$BASE/pub-mixed-clean.log" 2>&1; echo "mixed cleanup rc=$?" >/dev/null
check 'cleanup removed identity-matched template exe' test ! -e "$PW6/templates/mygozip-sfx-amd64.exe"
check 'cleanup removed identity-matched entries.jsonl' test ! -e "$PW6/templates/entries.jsonl"
check 'cleanup kept unknown user.txt' test -f "$PW6/templates/user.txt"
check 'cleanup kept replaced templates.json' grep -q 'replaced-template' "$PW6/templates/templates.json"
check 'cleanup kept replaced symlink' test -L "$PW6/modules/amd64/engine-build.json"
check 'cleanup kept external symlink target unchanged' test "$ext6_meta" = "$(snapshot_meta "$EXT6")" -a "$ext6_hash" = "$(snapshot "$EXT6")"
check 'cleanup kept non-empty templates dir' test -d "$PW6/templates"
check 'cleanup kept non-empty modules dir' test -d "$PW6/modules"
check 'cleanup removed now-empty bin dir' test ! -e "$PW6/bin"
check 'cleanup kept journal and run dir' test -f "$PR6/publish-journal.jsonl"
check 'cleanup reported kept entries' grep -q 'kept' "$BASE/pub-mixed-clean.log"

# P5: cleanup with the work path swapped to a symlink removes nothing
PW7="$BASE/pub-cleanup-swap"; rm -rf "$PW7" "$PW7.moved"; mkdir -p "$PW7"; PR7="$PW7/.run.p"; make_pub_run "$PR7" amd64
WID7=$(file_id "$PW7"); RID7=$(file_id "$PR7")
python3 "$PUB" publish --work "$PW7" --work-id "$WID7" --run "$PR7" --run-id "$RID7" --archs amd64 > /dev/null 2>&1 || fail 'swap publish'
mv "$PW7" "$PW7.moved"; ln -s "$PW7.moved" "$PW7"
python3 "$PUB" cleanup --work "$PW7" --work-id "$WID7" --run "$PR7" --run-id "$RID7" > "$BASE/pub-swap-clean.log" 2>&1 || true
check 'swapped work: cleanup removed nothing' test -f "$PW7.moved/templates/templates.json"
check 'swapped work: cleanup reported nothing removed' grep -q 'nothing removed' "$BASE/pub-swap-clean.log"

# P6: a symlink in the publish source is refused
PW8="$BASE/pub-src-link"; rm -rf "$PW8"; mkdir -p "$PW8"; PR8="$PW8/.run.p"; make_pub_run "$PR8" amd64
ln -s /etc/hosts "$PR8/out/link.txt"
WID8=$(file_id "$PW8"); RID8=$(file_id "$PR8")
expect_fail 'publish refuses symlink in source out' python3 "$PUB" publish --work "$PW8" --work-id "$WID8" --run "$PR8" --run-id "$RID8" --archs amd64
check 'source symlink: nothing published' test ! -e "$PW8/templates"

echo '== publish helper: mid-publish post-verify/rollback, truncated journal, journal failure =='
MIDRC=0
python3 - "$PUB" "$BASE" > "$BASE/pub-midpublish.out" 2>&1 <<'PY' || MIDRC=$?
import argparse, importlib.util, json, os, stat, sys
sys.dont_write_bytecode = True
pub, base = sys.argv[1], sys.argv[2]
spec = importlib.util.spec_from_file_location('publish_sfx', pub)
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
fails = []
def check(cond, msg):
    print(('ok: ' if cond else 'FAIL: ') + msg)
    if not cond: fails.append(msg)
def ident(path):
    st = os.lstat(path); return (st.st_dev, st.st_ino)
def rec_dir(rel, dev, ino):
    return {'kind': 'dir', 'rel': rel, 'dev': dev, 'ino': ino}
def rec_file(rel, dev, ino):
    return {'kind': 'file', 'rel': rel, 'dev': dev, 'ino': ino}
# A: parent renamed + symlinked to external mid-publish
wA = os.path.join(base, 'mid-A'); extA = os.path.join(base, 'mid-A-ext')
os.makedirs(wA); os.makedirs(extA)
wfd = os.open(wA, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW); wid = ident(wA)
created = []
os.mkdir('templates', 0o755, dir_fd=wfd)
tst = os.stat('templates', dir_fd=wfd, follow_symlinks=False); created.append(rec_dir('templates', tst.st_dev, tst.st_ino))
for _n in ('modules', 'bin'):
    os.mkdir(_n, 0o755, dir_fd=wfd)
    _s = os.stat(_n, dir_fd=wfd, follow_symlinks=False); created.append(rec_dir(_n, _s.st_dev, _s.st_ino))
tfd = os.open('templates', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=wfd)
fd = os.open('a.txt', os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o644, dir_fd=tfd); os.write(fd, b'own\n'); fst = os.fstat(fd); os.close(fd)
created.append(rec_file('templates/a.txt', fst.st_dev, fst.st_ino))
os.rename(os.path.join(wA, 'templates'), os.path.join(wA, 'templates.moved'))
os.symlink(extA, os.path.join(wA, 'templates'))
try:
    m.verify_published(wA, wid, wfd, created); check(False, 'mid-A post-verify rejects renamed+symlinked parent')
except m.PublishError as exc:
    check('identity changed' in str(exc) or 'changed' in str(exc), 'mid-A post-verify rejects renamed+symlinked parent')
rf, rd, kept = m.remove_entries(wfd, created)
check(kept >= 1, 'mid-A rollback keeps own file under swapped parent')
check(os.path.isfile(os.path.join(wA, 'templates.moved', 'a.txt')), 'mid-A moved parent content untouched')
check(os.path.islink(os.path.join(wA, 'templates')) and os.listdir(extA) == [], 'mid-A planted symlink/external untouched')
os.close(tfd); os.close(wfd)
# B: created leaf replaced by a symlink to an external file mid-publish
wB = os.path.join(base, 'mid-B'); extB = os.path.join(base, 'mid-B-ext'); os.makedirs(wB); os.makedirs(extB)
open(os.path.join(extB, 'target.txt'), 'w').write('external-target\n')
extB_before = ident(os.path.join(extB, 'target.txt'))
wfd = os.open(wB, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW); wid = ident(wB)
created = []
os.mkdir('templates', 0o755, dir_fd=wfd)
tst = os.stat('templates', dir_fd=wfd, follow_symlinks=False); created.append(rec_dir('templates', tst.st_dev, tst.st_ino))
for _n in ('modules', 'bin'):
    os.mkdir(_n, 0o755, dir_fd=wfd)
    _s = os.stat(_n, dir_fd=wfd, follow_symlinks=False); created.append(rec_dir(_n, _s.st_dev, _s.st_ino))
tfd = os.open('templates', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=wfd)
fd = os.open('a.txt', os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o644, dir_fd=tfd); os.write(fd, b'own\n'); fst = os.fstat(fd); os.close(fd)
created.append(rec_file('templates/a.txt', fst.st_dev, fst.st_ino))
os.unlink(os.path.join(wB, 'templates', 'a.txt'))
os.symlink(os.path.join(extB, 'target.txt'), os.path.join(wB, 'templates', 'a.txt'))
try:
    m.verify_published(wB, wid, wfd, created); check(False, 'mid-B post-verify rejects symlink-replaced leaf')
except m.PublishError as exc:
    check('identity changed' in str(exc), 'mid-B post-verify rejects symlink-replaced leaf')
rf, rd, kept = m.remove_entries(wfd, created)
check(kept >= 1 and os.path.islink(os.path.join(wB, 'templates', 'a.txt')), 'mid-B rollback keeps replaced symlink leaf')
check(ident(os.path.join(extB, 'target.txt')) == extB_before and open(os.path.join(extB, 'target.txt')).read() == 'external-target\n', 'mid-B external symlink target unchanged')
check(os.path.isdir(os.path.join(wB, 'templates')), 'mid-B non-empty dir kept')
os.close(tfd); os.close(wfd)
# C: rollback removes own empty dirs only
wC = os.path.join(base, 'mid-C'); os.makedirs(wC)
wfd = os.open(wC, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW); wid = ident(wC)
created = []
for name in ('templates', 'modules', 'bin'):
    os.mkdir(name, 0o755, dir_fd=wfd)
    st = os.stat(name, dir_fd=wfd, follow_symlinks=False); created.append(rec_dir(name, st.st_dev, st.st_ino))
m.verify_published(wC, wid, wfd, created)
rf, rd, kept = m.remove_entries(wfd, created)
check(rd == 3 and kept == 0 and os.listdir(wC) == [], 'mid-C rollback removes only own empty dirs')
os.close(wfd)
# D: unknown file inside own dir kept; own file removed; non-empty dir kept
wD = os.path.join(base, 'mid-D'); os.makedirs(wD)
wfd = os.open(wD, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW); wid = ident(wD)
created = []
os.mkdir('templates', 0o755, dir_fd=wfd)
tst = os.stat('templates', dir_fd=wfd, follow_symlinks=False); created.append(rec_dir('templates', tst.st_dev, tst.st_ino))
for _n in ('modules', 'bin'):
    os.mkdir(_n, 0o755, dir_fd=wfd)
    _s = os.stat(_n, dir_fd=wfd, follow_symlinks=False); created.append(rec_dir(_n, _s.st_dev, _s.st_ino))
tfd = os.open('templates', os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=wfd)
fd = os.open('own.txt', os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o644, dir_fd=tfd); os.write(fd, b'own\n'); fst = os.fstat(fd); os.close(fd)
created.append(rec_file('templates/own.txt', fst.st_dev, fst.st_ino))
with open(os.path.join(wD, 'templates', 'user.txt'), 'w') as f: f.write('unknown\n')
rf, rd, kept = m.remove_entries(wfd, created)
check(not os.path.exists(os.path.join(wD, 'templates', 'own.txt')), 'mid-D own file removed')
check(os.path.exists(os.path.join(wD, 'templates', 'user.txt')) and os.path.isdir(os.path.join(wD, 'templates')), 'mid-D unknown file and dir kept')
check(rd == 2 and kept == 1, 'mid-D removed only empty modules/bin dirs, kept non-empty templates')
os.close(tfd); os.close(wfd)
# E: truncated journal (partial write) cleanup keeps the unlisted file
wE = os.path.join(base, 'mid-E'); os.makedirs(wE)
runE = os.path.join(wE, '.run.p'); os.makedirs(runE + '/out'); os.makedirs(runE + '/modules/amd64/licenses'); os.makedirs(runE + '/bin')
open(runE + '/out/templates.json', 'w').write('{}\n')
open(runE + '/out/mygozip-sfx-amd64.exe', 'w').write('exe\n')
open(runE + '/modules/amd64/engine-build.json', 'w').write('{}\n')
open(runE + '/modules/amd64/licenses/Go.txt', 'w').write('lic\n')
open(runE + '/bin/assemble-sfx', 'w').write('#!/bin/sh\n')
widE = ident(wE); ridE = ident(runE)
argsE = argparse.Namespace(work=wE, work_id='%d:%d' % widE, run=runE, run_id='%d:%d' % ridE, archs='amd64', journal='publish-journal.jsonl')
rc = m.cmd_publish(argsE); check(rc == 0, 'mid-E publish rc 0')
jpath = os.path.join(runE, 'publish-journal.jsonl')
lines = open(jpath).read().splitlines()
last = json.loads(lines[-1])
open(jpath, 'w').write('\n'.join(lines[:-1]) + '\n' + lines[-1][:len(lines[-1]) // 2] + '\n')
open(os.path.join(wE, 'templates', 'unlisted.txt'), 'w').write('unknown\n')
rc = m.cmd_cleanup(argsE); check(rc == 0, 'mid-E cleanup rc 0 with truncated journal')
check(os.path.exists(os.path.join(wE, last['rel'])), 'mid-E file of truncated journal line kept residual')
check(os.path.exists(os.path.join(wE, 'templates', 'unlisted.txt')), 'mid-E unlisted unknown file kept')
check(not os.path.exists(os.path.join(wE, 'templates', 'mygozip-sfx-amd64.exe')), 'mid-E earlier listed file removed')
# F: journal creation failure publishes nothing and rolls back
wF = os.path.join(base, 'mid-F'); os.makedirs(wF)
runF = os.path.join(wF, '.run.p'); os.makedirs(runF + '/out'); os.makedirs(runF + '/modules/amd64'); os.makedirs(runF + '/bin')
open(runF + '/out/a.txt', 'w').write('a\n')
open(runF + '/modules/amd64/x.txt', 'w').write('x\n')
open(runF + '/bin/assemble-sfx', 'w').write('b\n')
os.mkdir(os.path.join(runF, 'publish-journal.jsonl'))
widF = ident(wF); ridF = ident(runF)
argsF = argparse.Namespace(work=wF, work_id='%d:%d' % widF, run=runF, run_id='%d:%d' % ridF, archs='amd64', journal='publish-journal.jsonl')
rc = m.cmd_publish(argsF); check(rc == 2, 'mid-F journal failure exit 2')
check(not os.path.exists(os.path.join(wF, 'templates')) and not os.path.exists(os.path.join(wF, 'modules')) and not os.path.exists(os.path.join(wF, 'bin')), 'mid-F journal failure publishes nothing')
sys.exit(1 if fails else 0)
PY
while IFS= read -r line; do
  case "$line" in
    'ok: '*) pass "${line#ok: }" ;;
    'FAIL: '*) fail "${line#FAIL: }" ;;
    *) echo "  midpublish: $line" ;;
  esac
done < "$BASE/pub-midpublish.out"
check 'midpublish driver exit 0' test "$MIDRC" -eq 0

echo '== failure cleanup in a fresh work dir keeps the run residual, removes nothing unknown =='
WCF="$BASE/wincore-fixture"; mkdir -p "$WCF/source-built" "$WCF/official/x64" "$WCF/official/arm64"
for f in source-built/NanaZip.Core.dll official/x64/NanaZip.Core.dll official/arm64/NanaZip.Core.dll; do printf 'dll\n' > "$WCF/$f"; done
CLW="$BASE/cleanup-fresh"; mkdir -p "$CLW"
SRC_BEFORE=$(snapshot "$FX"); SRC_META_BEFORE=$(snapshot_meta "$FX")
if "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$FX" --work "$CLW" --core-root "$WCF" --prepared-tree "$BASE/no-such-prepared" --manifest-mode full > "$BASE/cleanup-fresh.log" 2>&1; then fail 'fresh work failure exits nonzero'; else pass 'fresh work failure exits nonzero'; fi
check 'failure: run dir residual kept' bash -c 'ls -d "$1"/.run.* >/dev/null 2>&1' _ "$CLW"
check 'failure: no templates/modules/bin created' bash -c '[ ! -e "$1/templates" ] && [ ! -e "$1/modules" ] && [ ! -e "$1/bin" ]' _ "$CLW"
check 'failure: work holds only the residual run dir' bash -c '[ "$(ls -A "$1" | wc -l | tr -d " ")" -eq 1 ] && ls -A "$1" | grep -q "^\\.run\\."' _ "$CLW"
check 'failure: no publish journal at work root' test ! -e "$CLW/publish-journal.jsonl"
check 'failure: stderr explains residual run dir' grep -q 'residual diagnostic' "$BASE/cleanup-fresh.log"
check 'failure: source content unchanged' test "$SRC_BEFORE" = "$(snapshot "$FX")"
check 'failure: source mtime/layout unchanged' test "$SRC_META_BEFORE" = "$(snapshot_meta "$FX")"

echo '== TERM trap cleans only this run objects (SIGKILL residual is documented) =='
TERMW="$BASE/term-work"; mkdir -p "$TERMW"
SHIM="$BASE/slowbin"; mkdir -p "$SHIM"
printf '#!/bin/sh\necho $$ > "%s/shim.pid"\ntrap "exit 143" TERM\nsleep 60 &\nwait\n' "$BASE" > "$SHIM/go"
chmod +x "$SHIM/go"
rm -f "$BASE/shim.pid"
PATH="$SHIM:$PATH" "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$FX" --work "$TERMW" --core-root "$WCF" --prepared-tree "$BASE/no-such-prepared" --manifest-mode full > "$BASE/term.log" 2>&1 &
TPID=$!
for i in $(seq 1 200); do
  if ls -d "$TERMW"/.run.* >/dev/null 2>&1 && [ -f "$BASE/shim.pid" ]; then break; fi
  sleep 0.05
done
if ls -d "$TERMW"/.run.* >/dev/null 2>&1 && [ -f "$BASE/shim.pid" ]; then
  kill -TERM "$TPID" 2>/dev/null || true
  kill -TERM "$(cat "$BASE/shim.pid" 2>/dev/null)" 2>/dev/null || true
  TRC=0; if wait "$TPID"; then TRC=0; else TRC=$?; fi
  kill -KILL "$(cat "$BASE/shim.pid" 2>/dev/null)" 2>/dev/null || true
  check 'TERM exits 143' test "$TRC" -eq 143
  check 'TERM: run dir residual kept' bash -c 'ls -d "$1"/.run.* >/dev/null 2>&1' _ "$TERMW"
  check 'TERM: no templates/modules/bin created' bash -c '[ ! -e "$1/templates" ] && [ ! -e "$1/modules" ] && [ ! -e "$1/bin" ]' _ "$TERMW"
  check 'TERM: work holds only the residual run dir' bash -c '[ "$(ls -A "$1" | wc -l | tr -d " ")" -eq 1 ] && ls -A "$1" | grep -q "^\\.run\\."' _ "$TERMW"
  check 'TERM: stderr explains residual run dir' grep -q 'residual diagnostic' "$BASE/term.log"
  check 'TERM: source unchanged' test "$SRC_BEFORE" = "$(snapshot "$FX")"
else
  fail 'TERM probe did not reach the run dir/shim'
  kill -KILL "$TPID" 2>/dev/null || true
  kill -KILL "$(cat "$BASE/shim.pid" 2>/dev/null)" 2>/dev/null || true
  wait "$TPID" 2>/dev/null || true
fi

echo '== CLI failure with a planted work entry keeps it, removes nothing unknown =='
PLW="$BASE/plant-fail-work"; EXT="$BASE/plant-fail-ext"; rm -rf "$PLW" "$EXT"; mkdir -p "$PLW" "$EXT"; printf 'ext-keep\n' > "$EXT/keep.txt"
SHIM2="$BASE/plantbin"; rm -rf "$SHIM2"; mkdir -p "$SHIM2"
printf '#!/bin/sh\nif [ ! -e "%s/plant.done" ]; then : > "%s/plant.done"; ln -s "%s" "%s/templates"; fi\nexec "%s" "$@"\n' "$BASE" "$BASE" "$EXT" "$PLW" "$GO_REAL" > "$SHIM2/go"
chmod +x "$SHIM2/go"
rm -f "$BASE/plant.done"
ext_meta=$(snapshot_meta "$EXT"); ext_hash=$(snapshot "$EXT"); plw_meta=$(snapshot_meta "$PLW")
if PATH="$SHIM2:$PATH" "$HERE/build-sfx-host.sh" --arch amd64 --source-tree "$FX" --work "$PLW" --core-root "$WCF" --prepared-tree "$BASE/no-such-prepared" --manifest-mode full > "$BASE/plant-fail.log" 2>&1; then fail 'planted-failure CLI exits nonzero'; else pass 'planted-failure CLI exits nonzero'; fi
check 'planted-failure: planted symlink kept' test -L "$PLW/templates"
check 'planted-failure: planted symlink target unchanged' test -L "$PLW/templates" -a "$(readlink "$PLW/templates")" = "$EXT"
check 'planted-failure: external content unchanged' test "$ext_hash" = "$(snapshot "$EXT")"
check 'planted-failure: external meta unchanged' test "$ext_meta" = "$(snapshot_meta "$EXT")"
check 'planted-failure: run dir residual kept' bash -c 'ls -d "$1"/.run.* >/dev/null 2>&1' _ "$PLW"
check 'planted-failure: no modules/bin created' bash -c '[ ! -e "$1/modules" ] && [ ! -e "$1/bin" ]' _ "$PLW"
check 'planted-failure: stderr explains residual run dir' grep -q 'residual diagnostic' "$BASE/plant-fail.log"
echo '== notices population (private host source copy) =='
NH="$BASE/notices-host"
mkdir -p "$NH/cmd/mygozip-sfx/assets/embed" "$NH/cmd/mygozip-sfx/assets/notices" "$NH/docs/legal" "$NH/native/licenses/texts" "$NH/native/windows/licenses"
cp "$ROOT/cmd/mygozip-sfx/assets/assets.go" "$ROOT/cmd/mygozip-sfx/assets/assets_test.go" "$NH/cmd/mygozip-sfx/assets/"
printf 'module fixture\n\ngo 1.26\n' > "$NH/go.mod"
cp "$ROOT/LICENSE" "$ROOT/THIRD_PARTY_NOTICES.md" "$NH/"
cp "$ROOT/docs/legal/sfx-rebuilding.md" "$ROOT/docs/legal/rebuilding.md" "$NH/docs/legal/"
cp "$ROOT/native/licenses/README.md" "$ROOT/native/licenses/manifest.json" "$NH/native/licenses/"
cp "$ROOT/native/licenses/texts/"* "$NH/native/licenses/texts/"
cp "$ROOT/native/windows/licenses/"* "$NH/native/windows/licenses/"
printf 'module-placeholder\n' > "$NH/cmd/mygozip-sfx/assets/embed/PLACEHOLDER"
printf '{"sentinel":true}\n' > "$NH/cmd/mygozip-sfx/assets/embed/engine-build.json"
printf 'notices-placeholder\n' > "$NH/cmd/mygozip-sfx/assets/notices/PLACEHOLDER"
embed_before=$(snapshot "$NH/cmd/mygozip-sfx/assets/embed")
if populate_notices "$NH" amd64 source-built-amd64 local-tree full > "$BASE/notices.log" 2>&1; then pass 'populate_notices'; else fail 'populate_notices'; cat "$BASE/notices.log" >&2; fi
check 'SOURCE_INSTRUCTIONS.md is the SFX guide' cmp -s "$NH/cmd/mygozip-sfx/assets/notices/SOURCE_INSTRUCTIONS.md" "$ROOT/docs/legal/sfx-rebuilding.md"
check 'REBUILDING-MACOS.md is the unchanged Mac guide' cmp -s "$NH/cmd/mygozip-sfx/assets/notices/REBUILDING-MACOS.md" "$ROOT/docs/legal/rebuilding.md"
check 'notices placeholder removed' test ! -e "$NH/cmd/mygozip-sfx/assets/notices/PLACEHOLDER"
check 'embed dir untouched by notices' test "$embed_before" = "$(snapshot "$NH/cmd/mygozip-sfx/assets/embed")"
check 'notices did not add embed/notices' test ! -e "$NH/cmd/mygozip-sfx/assets/embed/notices"
check 'notices did not create engine-build.json' test ! -e "$NH/cmd/mygozip-sfx/assets/notices/engine-build.json"
for s in 'MyGoZip SFX host' 'NanaZip' 'Mile.Mobility' 'Go standard library' 'golang.org/x/sys' 'golang.org/x/text' 'SOURCE_INSTRUCTIONS.md' 'REBUILDING-MACOS.md' 'Core full-source' 'not a legal opinion' 'does not bundle' 'unsigned' 'expected/unverified'; do
  has_text "NOTICES.txt has: $s" "$NH/cmd/mygozip-sfx/assets/notices/NOTICES.txt" "$s"
done
check 'notices has Go license text' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/Go-1.27.3-LICENSE.txt"
check 'notices has x/sys license text' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/x-sys-v0.50.0-LICENSE.txt"
check 'notices has x/text license text' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/x-text-v0.43.0-LICENSE.txt"
check 'notices has NanaZip license' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/NanaZip-License.md"
check 'notices has Mile.Mobility license' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/Mile.Mobility-License.md"
check 'notices has LGPL-2.1' test -f "$NH/cmd/mygozip-sfx/assets/notices/licenses/LGPL-2.1.txt"
check 'notices has LICENSE' test -f "$NH/cmd/mygozip-sfx/assets/notices/LICENSE"
check 'notices has THIRD_PARTY_NOTICES' test -f "$NH/cmd/mygozip-sfx/assets/notices/THIRD_PARTY_NOTICES.md"
if ( cd "$NH" && GOPROXY=off go test -count=1 ./cmd/mygozip-sfx/assets ) > "$BASE/notices-go-test.log" 2>&1; then pass 'assets test passes on notices fixture'; else fail 'assets test passes on notices fixture'; cat "$BASE/notices-go-test.log" >&2; fi

echo '== SFX rebuild guide / README references =='
DOC="$ROOT/docs/legal/sfx-rebuilding.md"
check 'SFX guide exists' test -f "$DOC"
for s in 'MyGoZip Windows SFX host rebuild guide' 'build-sfx-host.sh' '--arch' '--commit' '--source-tree' '--work' '--core-root' '--prepared-tree' 'Go `1.27.3`' 'Node' 'Wine' '4202' '0af77d6b' 'NeedPinnedCore' 'official-msix-arm64' 'expected/unverified' 'SE_DACL_PROTECTED' 'INCONCLUSIVE' 'SOURCE_INSTRUCTIONS.md' 'REBUILDING-MACOS.md' 'unsigned' 'does not bundle' 'Core full-source'; do
  has_text "SFX guide has: $s" "$DOC" "$s"
done
check 'macOS rebuild guide is unchanged vs HEAD' bash -c 'cd "$1" && git rev-parse --verify HEAD >/dev/null 2>&1 && git diff --quiet HEAD -- docs/legal/rebuilding.md' _ "$ROOT"
check 'macOS guide still says macOS (not Windows SFX)' grep -q 'macOS arm64' "$ROOT/docs/legal/rebuilding.md"
check 'macOS guide does not claim SFX rebuild' bash -c '! grep -q "build-sfx-host.sh" "$1"' _ "$ROOT/docs/legal/rebuilding.md"
README="$HERE/README.md"
for s in 'docs/legal/sfx-rebuilding.md' 'test-build-sfx-host.sh' 'SOURCE_INSTRUCTIONS.md' 'REBUILDING-MACOS.md' 'source-built-amd64-live-dump-derived-expected-unverified' 'official-x64-live-dump-derived-expected-unverified' 'capabilitiesInputOrigin' 'Core full-source rebuild'; do
  has_text "README has: $s" "$README" "$s"
done

echo '== fresh-work docs and worker/host compare-responsibility wording =='
for s in 'Fresh-work policy' 'is not fresh' '.run.XXXXXX' 'SIGKILL' 'INT/TERM' 'never reuses' 'symlinks to external'; do
  has_text "SFX guide has fresh-work: $s" "$DOC" "$s"
done
for s in 'Fresh-work policy' 'is not fresh' '.run.XXXXXX' 'SIGKILL' 'INT/TERM' 'never reuses'; do
  has_text "README has fresh-work: $s" "$README" "$s"
done
check 'guide removes old marker reuse wording' bash -c '! grep -q "builder-owned and may be replaced" "$1"' _ "$DOC"
check 'README removes old marker reuse wording' bash -c '! grep -q "builder-owned and may be replaced" "$1"' _ "$README"
check 'guide no longer says runtime host compares live capabilities' bash -c '! grep -q "runtime host compares live capabilities" "$1"' _ "$DOC"
check 'guide states worker live DeepEqual responsibility' grep -q 'worker compares the live capabilities' "$DOC"
check 'guide states enginehost Hello ack responsibility' grep -q 'enginehost' "$DOC"
check 'README states worker live DeepEqual responsibility' grep -q 'worker compares the live capabilities' "$README"
check 'README states enginehost Hello ack responsibility' grep -q 'enginehost' "$README"
check 'guide no longer says runtime live DeepEqual' bash -c '! grep -q "runtime live DeepEqual" "$1"' _ "$DOC"

echo '== publish/cleanup docs (dirfd, identity, residual) =='
for s in 'publish-sfx.py' 'O_NOFOLLOW' 'O_EXCL' 'dev:ino' 'residual' 'not auto-deleted' 'journal'; do
  has_text "SFX guide has publish/cleanup: $s" "$DOC" "$s"
done
for s in 'publish-sfx.py' 'O_NOFOLLOW' 'O_EXCL' 'dev:ino' 'residual' 'not auto-deleted' 'journal'; do
  has_text "README has publish/cleanup: $s" "$README" "$s"
done
check 'guide removes old out-of-scope swap wording' bash -c '! grep -q "Concurrent adversarial replacement of the work dir is out of scope" "$1"' _ "$DOC"
check 'README removes old out-of-scope swap wording' bash -c '! grep -q "Concurrent adversarial replacement of the work dir is out of scope" "$1"' _ "$README"
check 'guide says not a sandbox / no universal same-UID race claim' bash -c 'grep -q "not a sandbox" "$1" && grep -q "same-UID" "$1"' _ "$DOC"
check 'README says not a sandbox / no universal same-UID race claim' bash -c 'grep -q "not a sandbox" "$1" && grep -q "same-UID" "$1"' _ "$README"

echo '== runtime/worker full-manifest schema unchanged (read-only checks) =='
check 'runtime strict decoder present' grep -q 'DisallowUnknownFields' "$ROOT/internal/sfxruntime/self.go"
check 'runtime strict decoder covers capabilities too' bash -c '[ "$(grep -c "DisallowUnknownFields" "$1/internal/sfxruntime/self.go")" -ge 2 ]' _ "$ROOT"
check 'worker live capabilities DeepEqual present' grep -q 'reflect.DeepEqual' "$ROOT/native/worker/wincom_manifest_windows.go"
check 'runtime resource verification does not include notices' bash -c '! grep -qs "notices" "$1/internal/sfxruntime/self.go" "$1/internal/sfxruntime/session.go"' _ "$ROOT"
check 'assets embeds notices separately from Runtime()' bash -c 'grep -q "go:embed all:notices" "$1/cmd/mygozip-sfx/assets/assets.go" && grep -q "embeddedNotices" "$1/cmd/mygozip-sfx/assets/assets.go"' _ "$ROOT"
check 'assembler resource schema independent of notices' bash -c '! grep -qs "notices" "$1/native/sfx/assemble-sfx/main.go"' _ "$ROOT"
check 'assembler still collects worker/core/support/licenses' grep -q 'RoleLicense' "$ROOT/native/sfx/assemble-sfx/main.go"
check 'builder keeps notices out of engine-build artifacts' bash -c '! grep -q "notices" "$1/native/sfx/assemble-sfx/main.go" && ! grep -q "runtime/notices" "$1/native/sfx/build-sfx-host.sh"' _ "$ROOT"
check 'builder label tokens present' grep -q 'source-built-amd64-live-dump-derived-expected-unverified' "$HERE/build-sfx-host.sh"
check 'builder official-only label present' grep -q 'official-x64-live-dump-derived-expected-unverified' "$HERE/build-sfx-host.sh"
check 'builder enforces fresh work' grep -q 'require_fresh_work' "$HERE/build-sfx-host.sh"
check 'builder refuses non-fresh work' grep -q 'is not fresh' "$HERE/build-sfx-host.sh"
check 'builder has no marker reuse' bash -c '! grep -q ".sfx-build-generated\|GEN_MARK\|ensure_output_dir" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder has no unconditional src rm' bash -c '! grep -q "rm -rf -- \"\$SRC\"" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder traps INT and TERM' bash -c 'grep -q "trap .exit 130. INT" "$1" && grep -q "trap .exit 143. TERM" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder source archive goes under the run dir' grep -q 'SRC="\$RUN_DIR/src-\$COMMIT"' "$HERE/build-sfx-host.sh"
check 'templates.json note names worker and enginehost responsibilities' bash -c 'grep -q "native worker compares" "$1" && grep -q "enginehost host compares" "$1" && ! grep -q "runtime host compares live capabilities" "$1"' _ "$HERE/build-sfx-host.sh"
check 'publish helper exists and compiles' python3 -c 'import sys; compile(open(sys.argv[1], "rb").read(), sys.argv[1], "exec")' "$PUB"
check 'publish helper uses O_NOFOLLOW and O_EXCL' bash -c 'grep -q "O_NOFOLLOW" "$1" && grep -q "O_EXCL" "$1"' _ "$PUB"
check 'publish helper uses dir_fd and identity check' bash -c 'grep -q "dir_fd=" "$1" && grep -q "identity changed" "$1"' _ "$PUB"
check 'publish helper has cleanup journal removal' bash -c 'grep -q "publish-journal.jsonl" "$1" && grep -q "def remove_entries" "$1"' _ "$PUB"
check 'builder outputs stay in run dir' grep -q 'OUT="$RUN_DIR/out"' "$HERE/build-sfx-host.sh"
check 'builder does not set OUT to work/templates' bash -c '! grep -q "OUT=\"\$WORK/templates\"" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder records work/run identity' bash -c 'grep -q "WORK_ID=\$(file_id" "$1" && grep -q "RUN_ID=\$(file_id" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder has no CREATED_DIRS marker list' bash -c '! grep -q "CREATED_DIRS" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder calls publish helper publish and cleanup' bash -c 'grep -q "publish-sfx.py\" publish" "$1" && grep -q "publish-sfx.py\" cleanup" "$1"' _ "$HERE/build-sfx-host.sh"
check 'builder cleanup has no rm -rf' bash -c '! sed -n "/^cleanup_on_failure()/,/^}/p" "$1" | grep -q "rm -rf"' _ "$HERE/build-sfx-host.sh"
check 'builder keeps run dir as residual (no rm -rf RUN_DIR)' bash -c '! grep -q "rm -rf -- \"\$RUN_DIR\"" "$1"' _ "$HERE/build-sfx-host.sh"

echo "RESULT: PASS=$PASS FAIL=$FAIL"
if [ "$FAIL" -ne 0 ]; then exit 1; fi
