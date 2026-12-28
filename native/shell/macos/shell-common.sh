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

# Outputs may only live under tmp/macos-finder-extension/. The lexical checks
# below reject . / .. segments, double slashes and paths outside that root
# before touching the filesystem. They are not symlink protection: the path is
# then walked and created one component at a time from the physical repository
# root using openat(2) with O_NOFOLLOW|O_DIRECTORY and mkdirat(2), through an
# embedded python3 helper (no separate tool file). Any existing symbolic link
# in tmp, tmp/macos-finder-extension or a component below it is refused before
# anything is created through it, so a refusal creates/writes nothing in a
# symlink target (and creates nothing at all for a symlink component).
# Validation and creation use directory descriptors, so no symlink is
# followed while resolving the output directory. Later build writes use the
# returned physical path; the guard does not defend against a same-user
# process racing that path after this function returns.
resolve_tmp_output_dir() {
    local requested="$1"
    local default="$2"
    command -v python3 > /dev/null 2>&1 || fail "python3 is required to validate the output directory safely"
    local resolved
    if ! resolved="$(MYGOZIP_OUT_REQUESTED="$requested" MYGOZIP_OUT_DEFAULT="$default" MYGOZIP_RESOLVE_REPO_ROOT="$REPO_ROOT" python3 - <<'PY'
import errno
import os
import stat
import sys


def fail(message):
    sys.stderr.write("error: " + message + "\n")
    sys.exit(2)


requested = os.environ.get("MYGOZIP_OUT_REQUESTED", "")
default = os.environ.get("MYGOZIP_OUT_DEFAULT", "")
repo_root = os.environ.get("MYGOZIP_RESOLVE_REPO_ROOT", "")
candidate = requested if requested else default

if not repo_root:
    fail("internal error: repository root is not known")
if not candidate:
    fail("output directory is empty")
if "\n" in candidate or "\r" in candidate:
    fail("output directory must not contain control characters")
if "//" in candidate:
    fail("output directory must not contain . or .. path segments")
if any(part in (".", "..") for part in candidate.split("/")):
    fail("output directory must not contain . or .. path segments")

tmp_root = os.path.join(repo_root, "tmp", "macos-finder-extension")
if candidate.rstrip("/") in (tmp_root, "tmp/macos-finder-extension"):
    fail("refusing to use tmp/macos-finder-extension itself as an output directory")
if candidate.startswith(tmp_root + "/"):
    relative = candidate[len(tmp_root) + 1:]
elif candidate.startswith("tmp/macos-finder-extension/"):
    relative = candidate[len("tmp/macos-finder-extension/"):]
else:
    fail("output directory must stay under tmp/macos-finder-extension/ (got %s)" % candidate)
components = [part for part in relative.split("/") if part]
if not components:
    fail("refusing to use tmp/macos-finder-extension itself as an output directory")

physical_repo = os.path.realpath(repo_root)
try:
    directory_fd = os.open(physical_repo, os.O_RDONLY | os.O_DIRECTORY)
except OSError as error:
    fail("cannot open repository root for output validation: %s" % error.strerror)

walk = ["tmp", "macos-finder-extension"] + components
try:
    for component in walk:
        if component in ("", ".", ".."):
            fail("output directory must not contain . or .. path segments")
        try:
            child_fd = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=directory_fd)
        except FileNotFoundError:
            try:
                os.mkdir(component, 0o755, dir_fd=directory_fd)
            except FileExistsError:
                pass
            except OSError as error:
                fail("cannot create output directory component %r: %s" % (component, error.strerror))
            try:
                child_fd = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=directory_fd)
            except OSError as error:
                fail("output directory component %r is not a real directory: %s" % (component, error.strerror))
        except OSError as error:
            try:
                info = os.lstat(component, dir_fd=directory_fd)
            except OSError:
                info = None
            if info is not None and stat.S_ISLNK(info.st_mode):
                fail("output directory must not traverse a symbolic link: component %r (refusing before creating anything through it)" % component)
            if error.errno == errno.ENOENT:
                fail("output directory component %r disappeared during validation" % component)
            fail("output directory component %r is not a real directory: %s" % (component, error.strerror))
        os.close(directory_fd)
        directory_fd = child_fd
    resolved = os.path.join(physical_repo, *walk)
finally:
    os.close(directory_fd)

sys.stdout.write(resolved)
PY
)"; then
        exit 2
    fi
    printf '%s' "$resolved"
}
