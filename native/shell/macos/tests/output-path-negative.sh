#!/bin/bash
# Output-directory safety checks for the macOS Finder Sync shell scripts.
#
# Fixtures live only in a private mktemp directory and under
# tmp/macos-finder-extension/test-run/output-path-negative. Symlink targets are
# always private fixtures (mktemp or the fixture base itself); no real user or
# system directory is referenced, written or removed.
#
# Covers: lexical scope/. /.. /root checks; a symlink leaf, parent, multi-level
# parent, internal symlink, dangling symlink and symlink to a file below the
# tmp root; a symlinked tmp base and a symlinked tmp/macos-finder-extension
# root in a private copy of the scripts; and positive controls. Rejections
# must exit 2 before any directory/file is created: read-only metadata
# snapshots of the private fixtures and symlink targets must be identical
# before and after each rejection (no output is not enough by itself).
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../shell-common.sh
source "$SCRIPT_DIR/../shell-common.sh"

BUILD_SCRIPT="$MACOS_DIR/build-macos-shell.sh"
MATERIALS_SCRIPT="$MACOS_DIR/generate-macos-materials.sh"

fail_test() {
    echo "OUTPUT-PATH NEGATIVE FAILURE: $*" >&2
    exit 1
}

command -v python3 > /dev/null 2>&1 || fail_test "python3 is required"
command -v mktemp > /dev/null 2>&1 || fail_test "mktemp is required"

EXTERNAL="$(mktemp -d "${TMPDIR:-/tmp}/mygozip-finder-output-path.XXXXXX")"
EXTERNAL="$(cd "$EXTERNAL" && pwd -P)"
FIXTURE_BASE="$TMP_ROOT/test-run/output-path-negative"

cleanup() {
    # Only the private mktemp tree and the fixture base under the allowed tmp
    # root are removed. rm -rf removes symlinks themselves without following
    # them; default user directories are never referenced.
    rm -rf "$EXTERNAL" "$FIXTURE_BASE"
}
trap cleanup EXIT

rm -rf "$FIXTURE_BASE"
mkdir -p "$FIXTURE_BASE/real" "$FIXTURE_BASE/nested-parent" \
    "$EXTERNAL/target" "$EXTERNAL/parent-target" \
    "$EXTERNAL/root-target" "$EXTERNAL/tmp-target"

F="$FIXTURE_BASE"
ln -s "$EXTERNAL/target" "$F/leaf-link"
ln -s "$EXTERNAL/parent-target" "$F/parent-link"
ln -s "$EXTERNAL/parent-target" "$F/nested-parent/deep-link"
ln -s "$F/real" "$F/in-link"
ln -s "$EXTERNAL/never-created" "$F/dangling-link"
printf 'canary\n' > "$F/plain-file"
ln -s "$F/plain-file" "$F/file-link"

# Read-only metadata snapshot (lstat only; never follows links, never writes).
snapshot_tree() {
    python3 - "$1" <<'PY'
import os
import stat
import sys

root = sys.argv[1]
rows = []


def record(path, rel):
    info = os.lstat(path)
    row = "%s|%o|%o|%d|%d|%d|%s" % (
        rel,
        stat.S_IFMT(info.st_mode),
        stat.S_IMODE(info.st_mode),
        info.st_size,
        info.st_mtime_ns,
        info.st_ino,
        "link:" + os.readlink(path) if stat.S_ISLNK(info.st_mode) else "",
    )
    rows.append(row)


record(root, ".")
for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
    dirnames.sort()
    filenames.sort()
    for name in dirnames + filenames:
        path = os.path.join(dirpath, name)
        record(path, os.path.relpath(path, root))
rows.sort()
sys.stdout.write("\n".join(rows))
PY
}

REJECTIONS=0
run_reject() {
    local label="$1"
    local expected="$2"
    shift 2
    local before_ext before_fix after_ext after_fix output rc
    before_ext="$(snapshot_tree "$EXTERNAL")"
    before_fix="$(snapshot_tree "$FIXTURE_BASE")"
    set +e
    output="$("$@" 2>&1)"
    rc=$?
    set -e
    if [[ "$rc" -ne 2 ]]; then
        echo "FAIL [$label]: expected exit 2, got $rc" >&2
        printf '%s\n' "$output" >&2
        fail_test "$label exit code"
    fi
    after_ext="$(snapshot_tree "$EXTERNAL")"
    after_fix="$(snapshot_tree "$FIXTURE_BASE")"
    if [[ "$before_ext" != "$after_ext" ]] || [[ "$before_fix" != "$after_fix" ]]; then
        echo "FAIL [$label]: private fixture/target metadata changed during a rejected run" >&2
        diff <(printf '%s\n' "$before_ext") <(printf '%s\n' "$after_ext") >&2 || true
        diff <(printf '%s\n' "$before_fix") <(printf '%s\n' "$after_fix") >&2 || true
        fail_test "$label modified filesystem metadata"
    fi
    case "$output" in
        *"$expected"*) ;;
        *)
            echo "FAIL [$label]: expected error containing: $expected" >&2
            printf '%s\n' "$output" >&2
            fail_test "$label error message"
            ;;
    esac
    REJECTIONS=$((REJECTIONS + 1))
    echo "rejected [$label] exit 2: $(printf '%s' "$output" | head -1)"
}

# ---------------------------------------------------------------------------
# Symlink components below the real tmp root, through both entry scripts.
# Parent-symlink cases first: an old mkdir -p would create directories at the
# symlink target before refusing.
for script in "$BUILD_SCRIPT" "$MATERIALS_SCRIPT"; do
    name="${script##*/}"
    run_reject "$name parent symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/parent-link/sub/evil"
    run_reject "$name multi-level parent symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/nested-parent/deep-link/child/evil"
    run_reject "$name leaf symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/leaf-link"
    run_reject "$name leaf symlink trailing slash" "symbolic link" \
        "$script" --fixture-dev --out "$F/leaf-link/"
    run_reject "$name child of leaf symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/leaf-link/evil"
    run_reject "$name internal symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/in-link/new"
    run_reject "$name dangling symlink" "symbolic link" \
        "$script" --fixture-dev --out "$F/dangling-link/evil"
    run_reject "$name symlink to file" "symbolic link" \
        "$script" --fixture-dev --out "$F/file-link/evil"
done
[[ ! -e "$EXTERNAL/target/evil" ]] || fail_test "leaf symlink target gained evil"
[[ ! -e "$EXTERNAL/parent-target/sub" ]] || fail_test "parent symlink target gained sub"
[[ ! -e "$F/real/new" ]] || fail_test "internal symlink target gained new"
[[ ! -e "$EXTERNAL/never-created" ]] || fail_test "dangling symlink target was created"

# ---------------------------------------------------------------------------
# Lexical and scope rejects on the real repository paths, both entry scripts.
ESCAPE_NAME="escape-output-path-negative-$$"
for script in "$BUILD_SCRIPT" "$MATERIALS_SCRIPT"; do
    name="${script##*/}"
    run_reject "$name tmp root itself" "refusing to use tmp/macos-finder-extension itself" \
        "$script" --fixture-dev --out "$TMP_ROOT"
    run_reject "$name tmp root itself with slash" "refusing to use tmp/macos-finder-extension itself" \
        "$script" --fixture-dev --out "$TMP_ROOT/"
    run_reject "$name relative tmp root itself" "refusing to use tmp/macos-finder-extension itself" \
        "$script" --fixture-dev --out "tmp/macos-finder-extension"
    run_reject "$name relative tmp root with slash" "refusing to use tmp/macos-finder-extension itself" \
        "$script" --fixture-dev --out "tmp/macos-finder-extension/"
    run_reject "$name repo tmp base" "must stay under tmp/macos-finder-extension" \
        "$script" --fixture-dev --out "$REPO_ROOT/tmp"
    run_reject "$name repository root" "must stay under tmp/macos-finder-extension" \
        "$script" --fixture-dev --out "$REPO_ROOT"
    run_reject "$name relative tmp base" "must stay under tmp/macos-finder-extension" \
        "$script" --fixture-dev --out "tmp"
    run_reject "$name absolute outside" "must stay under tmp/macos-finder-extension" \
        "$script" --fixture-dev --out "$EXTERNAL/absolute-outside"
    run_reject "$name build outside" "must stay under tmp/macos-finder-extension" \
        "$script" --fixture-dev --out "build/should-not-exist"
    run_reject "$name dotdot from tmp root" "must not contain . or .. path segments" \
        "$script" --fixture-dev --out "$TMP_ROOT/../$ESCAPE_NAME"
    run_reject "$name dotdot relative" "must not contain . or .. path segments" \
        "$script" --fixture-dev --out "tmp/macos-finder-extension/../$ESCAPE_NAME"
    run_reject "$name dot segment" "must not contain . or .. path segments" \
        "$script" --fixture-dev --out "$TMP_ROOT/./inside"
    run_reject "$name double slash" "must not contain . or .. path segments" \
        "$script" --fixture-dev --out "tmp/macos-finder-extension//double"
done
[[ ! -e "$REPO_ROOT/tmp/$ESCAPE_NAME" ]] || fail_test "dotdot output escaped into repo tmp"
[[ ! -e "$REPO_ROOT/build/should-not-exist" ]] || fail_test "build output directory was created outside the tmp root"
[[ ! -e "$TMP_ROOT/inside" ]] || fail_test "dot segment output directory was created"
[[ ! -e "$TMP_ROOT/double" ]] || fail_test "double slash output directory was created"
[[ ! -e "$EXTERNAL/absolute-outside" ]] || fail_test "absolute outside output directory was created"

# ---------------------------------------------------------------------------
# Private sandbox: symlinked tmp base and symlinked tmp/macos-finder-extension
# root. These fixtures are allowed to point outside the repository because the
# targets are still private fixture directories under $EXTERNAL.
make_sandbox() {
    local sandbox="$1"
    mkdir -p "$sandbox/native/shell/macos" "$sandbox/native/shell/generated"
    cp "$MACOS_DIR/shell-common.sh" "$MACOS_DIR/build-macos-shell.sh" "$MACOS_DIR/generate-macos-materials.sh" \
        "$sandbox/native/shell/macos/"
    cp -R "$MACOS_DIR/templates" "$MACOS_DIR/tools" "$sandbox/native/shell/macos/"
    cp "$GENERATED_DIR/ShellCommands.generated.swift" \
        "$GENERATED_DIR/macos-document-types.json" \
        "$GENERATED_DIR/shell-menu.json" \
        "$sandbox/native/shell/generated/"
}

SANDBOX_ROOT="$EXTERNAL/root-sandbox"
make_sandbox "$SANDBOX_ROOT"
mkdir -p "$SANDBOX_ROOT/tmp"
ln -s "$EXTERNAL/root-target" "$SANDBOX_ROOT/tmp/macos-finder-extension"
run_reject "root symlink build" "symbolic link: component 'macos-finder-extension'" \
    "$SANDBOX_ROOT/native/shell/macos/build-macos-shell.sh" --fixture-dev --out "tmp/macos-finder-extension/evil"
run_reject "root symlink materials" "symbolic link: component 'macos-finder-extension'" \
    "$SANDBOX_ROOT/native/shell/macos/generate-macos-materials.sh" --fixture-dev --out "tmp/macos-finder-extension/evil"
run_reject "root symlink build default out" "symbolic link: component 'macos-finder-extension'" \
    "$SANDBOX_ROOT/native/shell/macos/build-macos-shell.sh" --fixture-dev
run_reject "root symlink materials default out" "symbolic link: component 'macos-finder-extension'" \
    "$SANDBOX_ROOT/native/shell/macos/generate-macos-materials.sh" --fixture-dev
[[ -z "$(ls -A "$EXTERNAL/root-target")" ]] || fail_test "root symlink target was modified"

SANDBOX_TMP="$EXTERNAL/tmp-sandbox"
make_sandbox "$SANDBOX_TMP"
ln -s "$EXTERNAL/tmp-target" "$SANDBOX_TMP/tmp"
run_reject "tmp base symlink build" "symbolic link: component 'tmp'" \
    "$SANDBOX_TMP/native/shell/macos/build-macos-shell.sh" --fixture-dev --out "tmp/macos-finder-extension/evil"
run_reject "tmp base symlink materials" "symbolic link: component 'tmp'" \
    "$SANDBOX_TMP/native/shell/macos/generate-macos-materials.sh" --fixture-dev --out "tmp/macos-finder-extension/evil"
[[ -z "$(ls -A "$EXTERNAL/tmp-target")" ]] || fail_test "tmp base symlink target was modified"

# ---------------------------------------------------------------------------
# Positive controls: the same resolver still accepts valid outputs under a real
# sandbox tmp root and creates them as real directories.
SANDBOX_VALID="$EXTERNAL/valid-sandbox"
mkdir -p "$SANDBOX_VALID/native/shell/macos"
cp "$MACOS_DIR/shell-common.sh" "$SANDBOX_VALID/native/shell/macos/"
resolve_in_sandbox() {
    ( source "$SANDBOX_VALID/native/shell/macos/shell-common.sh"; resolve_tmp_output_dir "$1" "$2" )
}
check_accept() {
    local label="$1"
    local requested="$2"
    local default="$3"
    local expected_rel="$4"
    local output rc expected
    set +e
    output="$(resolve_in_sandbox "$requested" "$default" 2>&1)"
    rc=$?
    set -e
    if [[ "$rc" -ne 0 ]]; then
        echo "FAIL [$label]: expected acceptance, got exit $rc" >&2
        printf '%s\n' "$output" >&2
        fail_test "$label was not accepted"
    fi
    expected="$(cd "$SANDBOX_VALID" && pwd -P)/$expected_rel"
    if [[ "$output" != "$expected" ]]; then
        echo "FAIL [$label]: expected path $expected, got $output" >&2
        fail_test "$label returned the wrong path"
    fi
    [[ -d "$expected" ]] || fail_test "$label did not create a real directory"
    [[ ! -L "$expected" ]] || fail_test "$label produced a symlink instead of a real directory"
    echo "accepted [$label]: ${output#$EXTERNAL/}"
}
check_accept "nested" "tmp/macos-finder-extension/ok/nested" "" "tmp/macos-finder-extension/ok/nested"
check_accept "default output" "" "$SANDBOX_VALID/tmp/macos-finder-extension/build-fixture" "tmp/macos-finder-extension/build-fixture"
check_accept "trailing slash" "tmp/macos-finder-extension/ok-slash/" "" "tmp/macos-finder-extension/ok-slash"
check_accept "absolute" "$SANDBOX_VALID/tmp/macos-finder-extension/ok-absolute" "" "tmp/macos-finder-extension/ok-absolute"
check_accept "relative" "tmp/macos-finder-extension/ok-relative" "" "tmp/macos-finder-extension/ok-relative"
check_accept "existing" "tmp/macos-finder-extension/ok/nested" "" "tmp/macos-finder-extension/ok/nested"

echo
echo "OUTPUT-PATH NEGATIVE CHECKS PASSED: $REJECTIONS rejections; symlink fixtures and targets unchanged (metadata snapshot); valid nested outputs accepted."