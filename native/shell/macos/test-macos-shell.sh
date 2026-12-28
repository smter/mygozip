#!/bin/bash
# Test the macOS Finder Sync delivery: Swift core unit tests with the private
# fixture table, generated-table consumer tests, Go codec/parser cross-check of
# Swift vectors, fixture appex build + ad-hoc signature checks, fail-closed
# negative build checks, materials validation and static privacy/audit checks.
# Everything writes under tmp/macos-finder-extension/.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=shell-common.sh
source "$SCRIPT_DIR/shell-common.sh"

UNIT_ONLY=0
for argument in "$@"; do
    case "$argument" in
        --unit-only) UNIT_ONLY=1 ;;
        -h|--help)
            echo "Usage: test-macos-shell.sh [--unit-only]"
            exit 0
            ;;
        *) fail "unknown argument: $argument" ;;
    esac
done

BUILD_SCRIPT="$MACOS_DIR/build-macos-shell.sh"
MATERIALS_SCRIPT="$MACOS_DIR/generate-macos-materials.sh"
TEST_DIR="$TMP_ROOT/test-run"
VECTORS_DIR="$TMP_ROOT/vectors"
BUILD_OUT="$TMP_ROOT/build-fixture"
MATERIALS_OUT="$TMP_ROOT/materials-fixture"
LOG_DIR="$TEST_DIR/logs"

rm -rf "$TEST_DIR" "$VECTORS_DIR" "$BUILD_OUT" "$MATERIALS_OUT"
mkdir -p "$LOG_DIR" "$VECTORS_DIR"

step() {
    echo
    echo "== $* =="
}

fail_test() {
    echo "TEST FAILURE: $*" >&2
    exit 1
}

# ---------------------------------------------------------------------------
step "Swift unit tests (private fixture table, no real UserDefaults)"
xcrun --sdk macosx swiftc \
    -swift-version 5 \
    -target arm64-apple-macos13.0 \
    -module-name FinderShellTests \
    "$MACOS_DIR/FinderShellCore.swift" \
    "$MACOS_DIR/tests/fixtures/ShellCommands.fixture.swift" \
    "$MACOS_DIR/tests/main.swift" \
    -o "$TEST_DIR/FinderShellTests" > "$LOG_DIR/swift-unit-compile.txt" 2>&1
SHELL_FIXTURE_VECTORS_DIR="$VECTORS_DIR" "$TEST_DIR/FinderShellTests" | tee "$LOG_DIR/swift-unit.txt"
grep -q ' 0 failed$' "$LOG_DIR/swift-unit.txt" || fail_test "Swift unit tests reported failures"

# ---------------------------------------------------------------------------
step "Static safety, privacy and source-of-truth audits"
static_audit() {
    local problems=0
    local production_files=(
        "$MACOS_DIR/FinderShellCore.swift"
        "$MACOS_DIR/FinderSyncExtension.swift"
        "$MACOS_DIR/build-macos-shell.sh"
        "$MACOS_DIR/generate-macos-materials.sh"
        "$MACOS_DIR/shell-common.sh"
        "$MACOS_DIR/tools/compose-macos-companion.py"
    )

    # Actual invocations, not comments, of registration/system-setting/finder
    # reload commands must not exist in production sources or scripts.
    if grep -nE 'pluginkit|lsregister|systemsettings|System Settings|killall|osascript|defaults[[:space:]]+write|open[[:space:]]+-a' "${production_files[@]}" \
        | grep -vE ':[0-9]+:[[:space:]]*#'; then
        echo "AUDIT: forbidden registration/system-setting command reference"
        problems=1
    fi

    # UserDefaults is read-only and only in the policy source; tests never use
    # a real suite.
    if grep -nE '\.set\(|setObject|removeObject|register\(defaults|synchronize' "$MACOS_DIR"/*.swift | grep -vE ':[0-9]+:[[:space:]]*//'; then
        echo "AUDIT: UserDefaults write API in Swift sources"
        problems=1
    fi
    local suite_uses
    suite_uses="$(grep -c 'UserDefaults(suiteName:' "$MACOS_DIR/FinderShellCore.swift")"
    [[ "$suite_uses" -eq 1 ]] || { echo "AUDIT: expected exactly one UserDefaults(suiteName:) read source"; problems=1; }
    if grep -n 'UserDefaults.standard' "$MACOS_DIR"/*.swift; then
        echo "AUDIT: UserDefaults.standard use"
        problems=1
    fi
    if grep -rn 'UserDefaults' "$MACOS_DIR/tests" | grep -vE ':[0-9]+:[[:space:]]*//'; then
        echo "AUDIT: tests must not use real UserDefaults"
        problems=1
    fi

    # No network, keychain, or password access in the extension target.
    if grep -nE 'URLSession|NWConnection|CFSocket|import Network|SecItem|SecKeychain|kSecClass' "$MACOS_DIR"/*.swift; then
        echo "AUDIT: network/keychain API in Swift sources"
        problems=1
    fi

    # Production build and sources never compile or reference the private
    # fixture table.
    if grep -nE 'ShellCommands\.fixture|tests/fixtures' "$MACOS_DIR"/*.swift "$MACOS_DIR/build-macos-shell.sh" "$MACOS_DIR/generate-macos-materials.sh" "$MACOS_DIR/shell-common.sh"; then
        echo "AUDIT: production source/script references the private fixture"
        problems=1
    fi
    grep -q 'ShellCommands.generated.swift' "$MACOS_DIR/build-macos-shell.sh" || { echo "AUDIT: build script lacks the generated table path"; problems=1; }

    # No real home/log paths in the delivery; all fixtures are private/synthetic.
    # Patterns are assembled from pieces so this audit script does not match itself.
    local home_pattern="/Use""rs/"
    if grep -rn "$home_pattern" "$MACOS_DIR"; then
        echo "AUDIT: real user home path in delivery"
        problems=1
    fi
    local log_pattern="Library/Log""s"
    local logshow_pattern="log"" show"
    local varlog_pattern="/var/lo""g"
    if grep -nE "$log_pattern|$logshow_pattern|$varlog_pattern" "$MACOS_DIR"/*.swift "$MACOS_DIR"/*.sh "$MACOS_DIR"/tools/*.py; then
        echo "AUDIT: home/system log access"
        problems=1
    fi

    # The entitlements template keeps the explicit app group placeholder.
    grep -q '\${MYGOZIP_APP_GROUP}' "$MACOS_DIR/templates/FinderSync.entitlements.in" || { echo "AUDIT: entitlements template lost its explicit placeholder"; problems=1; }

    # MyGo fileAssociations/urlSchemes must not be used by the native code.
    if grep -nE 'fileAssociations|urlSchemes' "$MACOS_DIR"/*.swift; then
        echo "AUDIT: native code references MyGo fileAssociations/urlSchemes"
        problems=1
    fi

    if [[ "$problems" -eq 0 ]]; then
        echo "static audit: ok"
    fi
    return "$problems"
}
static_audit > "$LOG_DIR/static-audit.txt" 2>&1 || { cat "$LOG_DIR/static-audit.txt"; fail_test "static audit failed"; }
cat "$LOG_DIR/static-audit.txt"

if [[ "$UNIT_ONLY" -eq 1 ]]; then
    step "Go codec/parser cross-check of fixture vectors"
    if command -v go > /dev/null 2>&1; then
        cp "$MACOS_DIR/tests/go-crosscheck/crosscheck_test.go.txt" "$TEST_DIR/crosscheck_test.go"
        cat > "$TEST_DIR/overlay.json" <<OVERLAY
{"Replace":{"$REPO_ROOT/internal/shellbridge/zz_macos_finder_crosscheck_test.go":"$TEST_DIR/crosscheck_test.go"}}
OVERLAY
        (cd "$REPO_ROOT" && SHELL_FIXTURE_VECTORS_DIR="$VECTORS_DIR" go test -overlay "$TEST_DIR/overlay.json" -count=1 -run TestSwiftFixtureVectors -v ./internal/shellbridge) | tee "$LOG_DIR/go-crosscheck.txt"
    else
        echo "go not found; skipping cross-check in unit-only mode"
    fi
    echo
    echo "UNIT-ONLY RUN PASSED (generated-table build, materials and negative build checks were skipped)"
    exit 0
fi

# ---------------------------------------------------------------------------
step "Generated artifacts required for the production-shaped checks"
GENERATED_SWIFT="$GENERATED_DIR/ShellCommands.generated.swift"
require_generated_file "$GENERATED_SWIFT" "Swift shell table"
require_generated_file "$GENERATED_DIR/macos-document-types.json" "macOS document types"
require_generated_file "$GENERATED_DIR/shell-menu.json" "shell menu JSON"

step "Generated-table consumer tests"
xcrun --sdk macosx swiftc \
    -swift-version 5 \
    -target arm64-apple-macos13.0 \
    -module-name FinderShellGeneratedTests \
    "$MACOS_DIR/FinderShellCore.swift" \
    "$GENERATED_SWIFT" \
    "$MACOS_DIR/tests/generated/main.swift" \
    -o "$TEST_DIR/FinderShellGeneratedTests" > "$LOG_DIR/swift-generated-compile.txt" 2>&1
SHELL_GENERATED_VECTORS_DIR="$VECTORS_DIR" "$TEST_DIR/FinderShellGeneratedTests" | tee "$LOG_DIR/swift-generated.txt"
grep -q ' 0 failed$' "$LOG_DIR/swift-generated.txt" || fail_test "generated-table tests reported failures"

# ---------------------------------------------------------------------------
step "Fixture appex build (universal arm64+x86_64, ad-hoc, tmp only)"
"$BUILD_SCRIPT" --fixture-dev --out tmp/macos-finder-extension/build-fixture | tee "$LOG_DIR/build-fixture.txt"
grep -q 'signing: ad-hoc verified' "$LOG_DIR/build-fixture.txt" || fail_test "fixture appex build did not verify its ad-hoc signature"

step "Production build fail-closed checks (no MYGOZIP_APP_GROUP)"
NEG_DIR="$TEST_DIR/negative"
mkdir -p "$NEG_DIR"
if env -u MYGOZIP_APP_GROUP "$BUILD_SCRIPT" --out "tmp/macos-finder-extension/test-run/negative/missing-group" > "$NEG_DIR/build-missing-group.txt" 2>&1; then
    fail_test "production build without MYGOZIP_APP_GROUP unexpectedly succeeded"
fi
grep -q 'MYGOZIP_APP_GROUP is required' "$NEG_DIR/build-missing-group.txt" || fail_test "missing app group error was not explicit"
cat "$NEG_DIR/build-missing-group.txt"

if MYGOZIP_APP_GROUP='${MYGOZIP_APP_GROUP}' "$BUILD_SCRIPT" --out "tmp/macos-finder-extension/test-run/negative/placeholder-group" > "$NEG_DIR/build-placeholder-group.txt" 2>&1; then
    fail_test "production build with a template placeholder app group unexpectedly succeeded"
fi
cat "$NEG_DIR/build-placeholder-group.txt"

if MYGOZIP_APP_GROUP='group.com.mygozip.app.fixture-unverified' "$BUILD_SCRIPT" --out "tmp/macos-finder-extension/test-run/negative/fixture-group" > "$NEG_DIR/build-fixture-group.txt" 2>&1; then
    fail_test "production build with the fixture app group unexpectedly succeeded"
fi
cat "$NEG_DIR/build-fixture-group.txt"

if "$BUILD_SCRIPT" --fixture-dev --out "build/should-not-exist" > "$NEG_DIR/build-outside.txt" 2>&1; then
    fail_test "build allowed an output directory outside tmp/macos-finder-extension"
fi
[[ ! -e "build/should-not-exist" ]] || fail_test "build created a directory outside tmp before refusing"
cat "$NEG_DIR/build-outside.txt"

if "$BUILD_SCRIPT" --fixture-dev --out "tmp/macos-finder-extension/../escape" > "$NEG_DIR/build-dotdot.txt" 2>&1; then
    fail_test "build allowed a '..' output directory"
fi
[[ ! -e "tmp/escape" ]] || fail_test "build created a directory through '..' before refusing"
cat "$NEG_DIR/build-dotdot.txt"

# ---------------------------------------------------------------------------
step "Output-path guard: symlink components/roots, lexical escapes, metadata snapshots"
if ! bash "$MACOS_DIR/tests/output-path-negative.sh" 2>&1 | tee "$LOG_DIR/output-path-negative.txt"; then
    fail_test "output-path negative checks reported failures"
fi

# ---------------------------------------------------------------------------
step "Companion material generation (fixture mode) and fail-closed checks"
if env -u MYGOZIP_APP_GROUP -u MYGOZIP_APPEX_PATH "$MATERIALS_SCRIPT" --out "tmp/macos-finder-extension/test-run/negative/material-missing" > "$NEG_DIR/material-missing-group.txt" 2>&1; then
    fail_test "production material generation without MYGOZIP_APP_GROUP unexpectedly succeeded"
fi
cat "$NEG_DIR/material-missing-group.txt"

if MYGOZIP_APP_GROUP='group.com.mygozip.app.fixture-unverified' MYGOZIP_APPEX_PATH='/MyGoZipFixture/MyGoZipFinder.appex' "$MATERIALS_SCRIPT" --out "tmp/macos-finder-extension/test-run/negative/material-fixture-group" > "$NEG_DIR/material-fixture-group.txt" 2>&1; then
    fail_test "production material generation with the fixture app group unexpectedly succeeded"
fi
cat "$NEG_DIR/material-fixture-group.txt"

"$MATERIALS_SCRIPT" --fixture-dev --out tmp/macos-finder-extension/materials-fixture | tee "$LOG_DIR/materials.txt"

step "Material and bundle validation"
xcrun --sdk macosx swiftc \
    -swift-version 5 \
    -target arm64-apple-macos13.0 \
    -module-name ValidateMaterials \
    "$MACOS_DIR/tests/materials/main.swift" \
    -o "$TEST_DIR/ValidateMaterials" > "$LOG_DIR/validate-materials-compile.txt" 2>&1
APPEX="$BUILD_OUT/MyGoZipFinder.appex"
"$TEST_DIR/ValidateMaterials" \
    --document-types "$GENERATED_DIR/macos-document-types.json" \
    --companion "$MATERIALS_OUT/mygo.macos.companion.json" \
    --appex-info "$APPEX/Contents/Info.plist" \
    --entitlements "$BUILD_OUT/work/FinderSync.entitlements" \
    --app-group "group.com.mygozip.app.fixture-unverified" \
    --shell-menu "$GENERATED_DIR/shell-menu.json" | tee "$LOG_DIR/materials-validate.txt"
grep -q ' 0 failed' "$LOG_DIR/materials-validate.txt" || fail_test "materials validation reported failures"

step "Independent binary checks (lipo, codesign, vtool, class symbol)"
BIN="$APPEX/Contents/MacOS/MyGoZipFinder"
ARCHS="$(lipo -archs "$BIN")"
echo "architectures: $ARCHS"
case " $ARCHS " in *" arm64 "*) ;; *) fail_test "arm64 slice missing" ;; esac
case " $ARCHS " in *" x86_64 "*) ;; *) fail_test "x86_64 slice missing" ;; esac
lipo -info "$BIN" | tee "$LOG_DIR/lipo-info.txt"
codesign --verify --strict --verbose=2 "$APPEX" 2>&1 | tee "$LOG_DIR/codesign-verify.txt"
grep -q 'valid on disk' "$LOG_DIR/codesign-verify.txt" || fail_test "codesign verification did not report a valid bundle"
codesign --display --verbose=4 "$APPEX" > "$LOG_DIR/codesign-display.txt" 2>&1
grep -q 'Signature=adhoc' "$LOG_DIR/codesign-display.txt" || fail_test "bundle is not ad-hoc signed as expected"
grep -q 'TeamIdentifier=not set' "$LOG_DIR/codesign-display.txt" || fail_test "ad-hoc bundle unexpectedly claims a TeamIdentifier"
if codesign --display --entitlements :- "$APPEX" 2>/dev/null | grep -q 'get-task-allow'; then
    fail_test "embedded entitlements include get-task-allow"
fi
vtool -show-build "$BIN" > "$LOG_DIR/vtool.txt" 2>&1
[[ "$(grep -c 'minos 13.0' "$LOG_DIR/vtool.txt" || true)" -ge 2 ]] || fail_test "both slices must target macOS 13.0"
nm -a "$BIN" 2>/dev/null | grep -q '_TtC13MyGoZipFinder19FinderSyncExtension' || fail_test "FinderSyncExtension class symbol not found in the built binary"
echo "binary checks: ok"
[[ -f "$BUILD_OUT/UNVERIFIED_FIXTURE.txt" ]] || fail_test "fixture build lacks the UNVERIFIED marker"
grep -q 'appGroupRuntime=unverified' "$BUILD_OUT/build-info.txt" || fail_test "build info does not state App Group runtime is unverified"
grep -q 'finderLoading=unverified' "$BUILD_OUT/build-info.txt" || fail_test "build info does not state Finder loading is unverified"

# ---------------------------------------------------------------------------
step "Go codec/parser cross-check of Swift vectors (fixture + generated)"
command -v go > /dev/null 2>&1 || fail_test "go is required for the cross-check"
cp "$MACOS_DIR/tests/go-crosscheck/crosscheck_test.go.txt" "$TEST_DIR/crosscheck_test.go"
cat > "$TEST_DIR/overlay.json" <<OVERLAY
{"Replace":{"$REPO_ROOT/internal/shellbridge/zz_macos_finder_crosscheck_test.go":"$TEST_DIR/crosscheck_test.go"}}
OVERLAY
(cd "$REPO_ROOT" && SHELL_FIXTURE_VECTORS_DIR="$VECTORS_DIR" go test -overlay "$TEST_DIR/overlay.json" -count=1 -run TestSwiftFixtureVectors -v ./internal/shellbridge) | tee "$LOG_DIR/go-crosscheck.txt"
grep -q '^--- PASS: TestSwiftFixtureVectors' "$LOG_DIR/go-crosscheck.txt" || fail_test "Go cross-check did not pass"
TOKENS="$(grep -o 'cross-checked [0-9]* Swift tokens' "$LOG_DIR/go-crosscheck.txt" | grep -o '[0-9]*' | head -1)"
[[ "${TOKENS:-0}" -ge 27 ]] || fail_test "cross-check token count too low (${TOKENS:-0})"

# ---------------------------------------------------------------------------
echo
echo "ALL MACOS FINDER SYNC CHECKS PASSED"
echo "evidence logs: ${LOG_DIR#$REPO_ROOT/}"
echo "fixture build: ${APPEX#$REPO_ROOT/} (adhoc; App Group/Finder runtime unverified)"
echo "No registration, enablement, Finder reload, system setting change or default-handler change was performed."
