#!/usr/bin/env python3
"""Compose the MyGoZip macOS integration companion manifest.

Inputs are the generated macOS document-type fragment (task-153) and the
generated shell menu metadata. The output is a material for the future config
owner to merge into mygo.config.ts; it is not a MyGo config file and contains no
MyGo fileAssociations/urlSchemes keys. No export/default UTI declaration and no
registration is produced.
"""
import argparse
import json
import re
import sys


ALLOWED_DOC_KEYS = {
    "CFBundleTypeName",
    "CFBundleTypeRole",
    "LSHandlerRank",
    "LSItemContentTypes",
    "CFBundleTypeExtensions",
}
BROAD_UTIS = {
    "public.item",
    "public.data",
    "public.content",
    "public.archive",
    "public.composite-content",
    "public.disk-image",
    "public.executable",
    "public.folder",
    "public.directory",
    "public.text",
    "public.image",
    "public.source-code",
}
EXT_RE = re.compile(r"^[a-z0-9]+$")
MANIFEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
CONTROL_RE = re.compile(r"[\x00-\x1f\x7f]")


def fail(message):
    print("error: " + message, file=sys.stderr)
    sys.exit(2)


def load_json(path, what):
    try:
        with open(path, "r", encoding="utf-8") as handle:
            return json.load(handle)
    except OSError as error:
        fail(f"cannot read {what}: {error}")
    except json.JSONDecodeError as error:
        fail(f"{what} is not valid JSON: {error}")


def validate_document_types(value):
    if not isinstance(value, list) or not value:
        fail("CFBundleDocumentTypes must be a non-empty array")
    seen_extensions = set()
    seen_names = set()
    seen_utis = set()
    uti_count = 0
    extension_only_count = 0
    for index, document in enumerate(value):
        where = f"CFBundleDocumentTypes[{index}]"
        if not isinstance(document, dict):
            fail(where + " must be an object")
        extra = set(document) - ALLOWED_DOC_KEYS
        if extra:
            fail(where + " has unsupported keys: " + ", ".join(sorted(extra)))
        name = document.get("CFBundleTypeName")
        if not isinstance(name, str) or not name.strip():
            fail(where + " needs a non-empty CFBundleTypeName")
        if name in seen_names:
            fail(where + " duplicates a CFBundleTypeName")
        seen_names.add(name)
        if document.get("CFBundleTypeRole") != "Viewer":
            fail(where + " CFBundleTypeRole must be Viewer")
        if document.get("LSHandlerRank") != "Alternate":
            fail(where + " LSHandlerRank must be Alternate (never Default)")
        has_utis = "LSItemContentTypes" in document
        has_extensions = "CFBundleTypeExtensions" in document
        if has_utis == has_extensions:
            fail(where + " must use exactly one of LSItemContentTypes or CFBundleTypeExtensions")
        if has_utis:
            utis = document["LSItemContentTypes"]
            if not isinstance(utis, list) or not utis:
                fail(where + " LSItemContentTypes must be a non-empty array")
            for uti in utis:
                if not isinstance(uti, str) or not uti:
                    fail(where + " has an invalid UTI")
                if uti in BROAD_UTIS:
                    fail(where + " declares an overly broad UTI: " + uti)
                if uti in seen_utis:
                    fail(where + " duplicates a UTI")
                seen_utis.add(uti)
                uti_count += 1
        else:
            extensions = document["CFBundleTypeExtensions"]
            if not isinstance(extensions, list) or not extensions:
                fail(where + " CFBundleTypeExtensions must be a non-empty array")
            for extension in extensions:
                if not isinstance(extension, str) or not EXT_RE.match(extension):
                    fail(where + " must use simple lowercase extensions")
                if extension in seen_extensions:
                    fail(where + " duplicates an extension")
                seen_extensions.add(extension)
                extension_only_count += 1
    if uti_count == 0:
        fail("document types must cover the known system UTI path")
    if extension_only_count == 0:
        fail("document types must cover the extension fallback path")
    return len(value), uti_count, extension_only_count


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--document-types", required=True)
    parser.add_argument("--shell-menu", required=True)
    parser.add_argument("--app-group", required=True)
    parser.add_argument("--appex-path", required=True)
    parser.add_argument("--fixture-dev", choices=["0", "1"], default="0")
    parser.add_argument("--out", required=True)
    args = parser.parse_args()

    fixture = args.fixture_dev == "1"
    app_group = args.app_group
    if not app_group or CONTROL_RE.search(app_group):
        fail("app group is empty or contains control characters")
    if not fixture and ("${" in app_group or "PLACEHOLDER" in app_group.upper()):
        fail("production app group still contains a placeholder")
    appex_path = args.appex_path
    if not appex_path or CONTROL_RE.search(appex_path):
        fail("appex path is empty or contains control characters")
    if not fixture and "${" in appex_path:
        fail("production material needs MYGOZIP_APPEX_PATH (the built appex path) instead of a placeholder")

    document_root = load_json(args.document_types, "macos-document-types.json")
    if not isinstance(document_root, dict) or set(document_root) != {"CFBundleDocumentTypes"}:
        fail("macos-document-types.json must be exactly a CFBundleDocumentTypes object")
    documents = document_root["CFBundleDocumentTypes"]
    count, uti_count, extension_count = validate_document_types(documents)

    shell_menu = load_json(args.shell_menu, "shell-menu.json")
    if not isinstance(shell_menu, dict) or not isinstance(shell_menu.get("payload"), dict):
        fail("shell-menu.json has an unexpected wrapper shape")
    manifest_version = shell_menu.get("manifestVersion")
    if not isinstance(manifest_version, str) or not MANIFEST_RE.match(manifest_version):
        fail("shell-menu.json manifestVersion is not sha256:<64 lowercase hex>")

    companion = {
        "schema": "mygozip.macos-integration-companion",
        "schemaVersion": 1,
        "fixtureDev": fixture,
        "manifestVersion": manifest_version,
        "generatedFrom": {
            "documentTypes": "native/shell/generated/macos-document-types.json",
            "shellMenu": "native/shell/generated/shell-menu.json",
        },
        "appGroup": app_group,
        "macos": {
            "infoPlist": {
                "CFBundleDocumentTypes": documents,
                "CFBundleURLTypes": [
                    {
                        "CFBundleURLName": "com.mygozip.app.shell",
                        "CFBundleURLSchemes": ["mygozip"],
                        "CFBundleTypeRole": "Viewer",
                    }
                ],
            },
            "extensions": [{"path": appex_path}],
        },
        "unverified": [
            "App Group entitlement runtime authorization (no Developer ID/Team ID/provisioning is generated or verified)",
            "Finder Sync election/loading and real Finder menus",
            "real Open With/default-handler behavior and LaunchServices registration effects",
        ],
        "integrationNotes": [
            "The future config owner merges macos.infoPlist and macos.extensions into mygo.config.ts; do not use MyGo fileAssociations or global urlSchemes.",
            "Open With entries are static Viewer/Alternate candidates; no UTI is exported and no default handler is claimed or changed.",
            "The app and the Finder Sync extension must use the same configured App Group; this material does not write UserDefaults or register anything.",
            "No registration, enablement, Finder reload, system setting change or default-handler change is performed by this task.",
        ],
    }

    try:
        with open(args.out, "w", encoding="utf-8") as handle:
            json.dump(companion, handle, ensure_ascii=False, indent=2)
            handle.write("\n")
    except OSError as error:
        fail(f"cannot write companion manifest: {error}")

    print(f"document types: {count} ({uti_count} UTIs, {extension_count} extension-only entries)")
    print(f"manifestVersion: {manifest_version}")
    print(f"appGroup: {app_group} (fixtureDev={1 if fixture else 0})")


if __name__ == "__main__":
    main()
