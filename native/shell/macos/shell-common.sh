#!/bin/bash
# Shared helpers for the macOS Finder Sync shell scripts (sourced, not run).
# shellcheck shell=bash

MACOS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$MACOS_DIR/../../.." && pwd)"
TMP_ROOT="$REPO_ROOT/tmp/macos-finder-extension"
GENERATED_DIR="$REPO_ROOT/native/shell/generated"
FIXTURE_APP_GROUP="group.com.mygozip.app.fixture-unverified"

fail() {
    echo "error: $*" >&2
    exit 2
}

# Production app group must be supplied explicitly. The template placeholder,
# shell characters and obvious fixture/example values are rejected instead of
# being silently replaced with a made-up Team ID.
validate_production_app_group() {
    local value="${1:-}"
    [[ -n "$value" ]] || fail "MYGOZIP_APP_GROUP is required for a production build; the entitlement template deliberately contains an explicit placeholder"
    case "$value" in
        *'$'*|*'{'*|*'}'*|*[[:space:]]*)
            fail "MYGOZIP_APP_GROUP must not contain placeholders, whitespace or shell characters"
            ;;
    esac
    [[ "$value" =~ ^[A-Za-z0-9][A-Za-z0-9.-]{2,199}$ ]] || fail "MYGOZIP_APP_GROUP is not a plausible app group identifier"
    local lower
    lower="$(printf '%s' "$value" | tr '[:upper:]' '[:lower:]')"
    case "$lower" in
        *placeholder*|*example*|*fixture*|*unverified*)
            fail "MYGOZIP_APP_GROUP must be the real configured app group, not a placeholder/fixture value"
            ;;
    esac
}

resolve_app_group() {
    local fixture="$1"
    if [[ "$fixture" -eq 1 ]]; then
        printf '%s' "$FIXTURE_APP_GROUP"
        return
    fi
    validate_production_app_group "${MYGOZIP_APP_GROUP:-}"
    printf '%s' "$MYGOZIP_APP_GROUP"
}

require_generated_file() {
    local path="$1"
    local what="$2"
    [[ -f "$path" ]] || fail "required generated ${what} is missing: ${path#$REPO_ROOT/} (produced by the task-153 unified generator; production builds never fall back to the private test fixture)"
    [[ -s "$path" ]] || fail "required generated ${what} is empty: ${path#$REPO_ROOT/}"
}

# Outputs may only live under tmp/macos-finder-extension/. The lexical check
# happens before any directory is created; after creating the directory the
# real path is checked again so a symlink cannot redirect the build.
resolve_tmp_output_dir() {
    local requested="$1"
    local default="$2"
    local candidate="${requested:-$default}"
    mkdir -p "$TMP_ROOT"
    local tmp_root
    tmp_root="$(cd "$TMP_ROOT" && pwd -P)"
    case "$candidate" in
        *"/../"*|*"/.."|*"/./"*|*"/."|*"//"*)
            fail "output directory must not contain . or .. path segments"
            ;;
    esac
    case "$candidate" in
        "$TMP_ROOT"/*) ;;
        "tmp/macos-finder-extension"/*) candidate="$REPO_ROOT/$candidate" ;;
        *) fail "output directory must stay under tmp/macos-finder-extension/ (got $candidate)" ;;
    esac
    mkdir -p "$candidate"
    local resolved
    resolved="$(cd "$candidate" && pwd -P)"
    [[ "$resolved" != "$tmp_root" ]] || fail "refusing to use tmp/macos-finder-extension itself as an output directory"
    case "$resolved/" in
        "$tmp_root"/*) ;;
        *) fail "output directory resolves outside tmp/macos-finder-extension/: $resolved" ;;
    esac
    printf '%s' "$resolved"
}
