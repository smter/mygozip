#!/bin/bash
# Compose macOS Open With / bridge companion material from the generated
# task-153 associations and shell-menu outputs. No build, registration or
# handler/default change happens here; output stays under tmp/.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=shell-common.sh
source "$SCRIPT_DIR/shell-common.sh"

FIXTURE_DEV=0
OUT_REQUESTED=""

usage() {
    cat <<'USAGE'
Usage: generate-macos-materials.sh [--fixture-dev] [--out DIR]

Reads native/shell/generated/macos-document-types.json and shell-menu.json.
Production material requires MYGOZIP_APP_GROUP and MYGOZIP_APPEX_PATH; a
fixture material explicitly marks itself as unverified. The output is a
companion manifest for a later config owner, not a mygo.config.ts file.
USAGE
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --fixture-dev) FIXTURE_DEV=1; shift ;;
        --out)
            [[ $# -ge 2 ]] || fail "--out requires a directory"
            OUT_REQUESTED="$2"
            shift 2
            ;;
        -h|--help) usage; exit 0 ;;
        *) fail "unknown argument: $1" ;;
    esac
done

DOCUMENT_TYPES="$GENERATED_DIR/macos-document-types.json"
SHELL_MENU="$GENERATED_DIR/shell-menu.json"
require_generated_file "$DOCUMENT_TYPES" "macOS document types"
require_generated_file "$SHELL_MENU" "shell menu JSON"

APP_GROUP="$(resolve_app_group "$FIXTURE_DEV")"

APPEX_PATH="${MYGOZIP_APPEX_PATH:-}"
if [[ -z "$APPEX_PATH" ]]; then
    if [[ "$FIXTURE_DEV" -eq 1 ]]; then
        APPEX_PATH='${MYGOZIP_APPEX_PATH}'
    else
        fail "MYGOZIP_APPEX_PATH is required for production material (the path to the built MyGoZipFinder.appex)"
    fi
fi

if [[ -n "$OUT_REQUESTED" ]]; then
    OUT="$(resolve_tmp_output_dir "$OUT_REQUESTED" "")"
else
    if [[ "$FIXTURE_DEV" -eq 1 ]]; then
        OUT="$(resolve_tmp_output_dir "" "$TMP_ROOT/materials-fixture")"
    else
        OUT="$(resolve_tmp_output_dir "" "$TMP_ROOT/materials")"
    fi
fi

rm -rf "$OUT"
mkdir -p "$OUT"

command -v python3 > /dev/null 2>&1 || fail "python3 is required to compose the companion manifest"
python3 "$SCRIPT_DIR/tools/compose-macos-companion.py" \
    --document-types "$DOCUMENT_TYPES" \
    --shell-menu "$SHELL_MENU" \
    --app-group "$APP_GROUP" \
    --appex-path "$APPEX_PATH" \
    --fixture-dev "$FIXTURE_DEV" \
    --out "$OUT/mygo.macos.companion.json"

if [[ "$FIXTURE_DEV" -eq 1 ]]; then
    cat > "$OUT/UNVERIFIED_FIXTURE.txt" <<MARKER
UNVERIFIED FIXTURE MATERIAL — NOT FOR DISTRIBUTION

The companion manifest uses the explicit fixture App Group and the placeholder
appex path. It is for validation of the generator/validator pipeline only.
App Group runtime authorization, Finder Sync loading, real Finder menus and
Open With behavior are NOT verified. No registration or system change happened.
MARKER
fi

echo "materials: ${OUT#$REPO_ROOT/}/mygo.macos.companion.json"
echo "fixtureDev=$FIXTURE_DEV (not a mygo.config.ts; no registration)"
