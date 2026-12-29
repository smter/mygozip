#!/usr/bin/env bash
# Tiny-fixture probes for native/sfx/build-sfx-host.sh.
#
# No full template build, no network, no Wine, no user payload: this script
# sources the builder's helper functions (MYGOZIP_SFX_BUILD_LIB_ONLY=1) and
# checks labels, safe --source-tree copying (inside/outside work, same/alias,
# shell-metachar paths, exclusions without source writes), notices/docs content,
# failure cleanup, and the unchanged runtime/worker full-manifest schema.
set -euo pipefail

HERE=$(CDPATH= cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(CDPATH= cd -- "$HERE/../.." && pwd)

BASE="$ROOT/tmp/volce-sfx-build-hardening/test-run"
# Resolve the shared module cache BEFORE overriding HOME: `go env` in this repo
# would otherwise auto-select/download the Go 1.27.3 toolchain into the private
# HOME. The fixture tests only use the shared read-only cache.
GOMC=$(go env GOMODCACHE 2>/dev/null || true)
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
  printf 'module fixture\n' > "$d/go.mod"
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

echo '== failure cleanup removes only own created/generated subtrees =='
CLW="$BASE/cleanup-work"
mkdir -p "$CLW/templates" "$CLW/modules" "$CLW/bin" "$CLW/host-src-amd64" "$CLW/postmerge-amd64" "$CLW/caps-module-amd64" "$CLW/wine-amd64" "$CLW/src" "$CLW/.run.test/out"
printf 'prior-output\n' > "$CLW/templates/old.txt"
printf 'user-foreign-host-src\n' > "$CLW/host-src-amd64/keep.txt"
printf 'user-foreign-postmerge\n' > "$CLW/postmerge-amd64/keep.txt"
printf 'user-foreign-caps\n' > "$CLW/caps-module-amd64/keep.txt"
printf 'user-foreign-wine\n' > "$CLW/wine-amd64/keep.txt"
printf 'keep\n' > "$CLW/src/keep.txt"
printf 'run-staging\n' > "$CLW/.run.test/out/partial.exe"
printf 'templates\nmodules\nbin\n' > "$CLW/.sfx-build-generated"
( WORK="$CLW"; RUN_DIR="$CLW/.run.test"; CREATED_DIRS=$'templates\nmodules\nbin\n'; trap cleanup_on_failure EXIT; false ) >/dev/null 2>&1 || true
check 'cleanup removed own run dir' test ! -e "$CLW/.run.test"
check 'cleanup removed created templates dir' test ! -e "$CLW/templates"
check 'cleanup removed created modules dir' test ! -e "$CLW/modules"
check 'cleanup removed created bin dir' test ! -e "$CLW/bin"
check 'cleanup kept foreign host-src-amd64' test -f "$CLW/host-src-amd64/keep.txt"
check 'cleanup kept foreign postmerge-amd64' test -f "$CLW/postmerge-amd64/keep.txt"
check 'cleanup kept foreign caps-module-amd64' test -f "$CLW/caps-module-amd64/keep.txt"
check 'cleanup kept foreign wine-amd64' test -f "$CLW/wine-amd64/keep.txt"
check 'cleanup kept source tree' test -f "$CLW/src/keep.txt"

echo '== output dirs: refuse foreign, mark own, keep pre-existing marked =='
OW="$BASE/output-work"
mkdir -p "$OW/templates"
printf 'user-file\n' > "$OW/templates/user.txt"
if ( WORK="$OW"; GEN_MARK="$OW/.sfx-build-generated"; CREATED_DIRS=""; ensure_output_dir templates ) >/dev/null 2>&1; then fail 'foreign templates dir refused'; else pass 'foreign templates dir refused'; fi
check 'foreign templates content kept' test -f "$OW/templates/user.txt"
OW2="$BASE/output-work2"
mkdir -p "$OW2"
( WORK="$OW2"; GEN_MARK="$OW2/.sfx-build-generated"; CREATED_DIRS=""; ensure_output_dir templates; ensure_output_dir modules ) >/dev/null 2>&1 || true
check 'new output dirs created' test -d "$OW2/templates" -a -d "$OW2/modules"
check 'new output dirs marked' bash -c 'grep -qxF templates "$1/.sfx-build-generated" && grep -qxF modules "$1/.sfx-build-generated"' _ "$OW2"
( WORK="$OW2"; GEN_MARK="$OW2/.sfx-build-generated"; CREATED_DIRS=""; ensure_output_dir templates ) >/dev/null 2>&1 && pass 'marked output dir accepted on re-run' || fail 'marked output dir accepted on re-run'
if ( WORK="$OW2"; GEN_MARK="$OW2/.sfx-build-generated"; CREATED_DIRS=""; mkdir -p "$OW2/modules/amd64"; printf 'foreign\n' > "$OW2/modules/amd64/keep.txt"; ensure_output_dir modules/amd64 ) >/dev/null 2>&1; then fail 'foreign unmarked modules/amd64 refused'; else pass 'foreign unmarked modules/amd64 refused'; fi
check 'foreign modules/amd64 content kept' test -f "$OW2/modules/amd64/keep.txt"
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

echo "RESULT: PASS=$PASS FAIL=$FAIL"
if [ "$FAIL" -ne 0 ]; then exit 1; fi
