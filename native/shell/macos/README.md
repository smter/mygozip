# macOS Finder Sync extension and non-default Open With materials

This directory contains the macOS native shell delivery for task-149
(tree `tree-444294fa1ddf29fd`, ticket [102](../../../.scratch/mygozip-implementation/issues/102-macos-finder-extension.md)).
It is a **compile / ad-hoc-verification delivery**, not a registered system
integration. Nothing here registers, enables, disables or reloads an extension
or changes Finder, LaunchServices, default handlers or System Settings.

## Contents

| Path | Purpose |
| --- | --- |
| `FinderShellCore.swift` | Pure logic: strict shared-policy parser, selection predicates, menu model, bridge token/URL construction, local-volume scope. |
| `FinderSyncExtension.swift` | Thin `FIFinderSync` principal class: monitors local mount roots, builds `NSMenu` from the core model, opens `mygozip://run?t=<token>` via `NSWorkspace`. |
| `templates/FinderSync.Info.plist.in` | Appex Info.plist template (version placeholder). |
| `templates/FinderSync.entitlements.in` | Sandbox + App Group entitlement template with the explicit `${MYGOZIP_APP_GROUP}` placeholder. |
| `build-macos-shell.sh` | Universal arm64+x86_64 build, bundle assembly, ad-hoc codesign and verification under `tmp/macos-finder-extension/`. |
| `generate-macos-materials.sh` + `tools/compose-macos-companion.py` | Compose the companion manifest for the future `mygo.config.ts` owner from generated task-153 materials. |
| `tests/` | Swift unit tests with a private schema-matching fixture, generated-table consumer tests, materials validator, and the Go cross-check test source. |
| `test-macos-shell.sh` | Runs all checks and log capture (all output under `tmp/macos-finder-extension/`). |

Generated inputs are **not** in this directory; they are owned by task-153:

- `native/shell/generated/ShellCommands.generated.swift` (`enum ShellManifest`)
- `native/shell/generated/macos-document-types.json`
- `native/shell/generated/shell-menu.json`

The wire contract is owned by task-146:
`tmp/system-integration-core/CONTRACT.md` and the Go implementation in
`internal/shellbridge` and `internal/integration`. Do not fork those schemas
here. The generator interface is `tmp/shell-manifest-generator/CONTRACT.md`.

## What the extension does

1. **Menu presence only**: `menu(for:)` handles `.contextualMenuForItems`
   (selected items). Container, sidebar and toolbar menus are not provided.
   The menu lists commands from the generated table filtered by the runtime
   policy, `legacyExtras`, and the generated selection predicates:
   `any`, `allArchives`, `singleArchive`, `singleRegularFile`.
   Archive classification uses only the generated
   `readableExtensions` set; the extension never parses archive content or
   reimplements format detection.
2. **Grouped labels from one source**: groups, order, separators, English /
   zh-Hans labels, label argument templates (`%s`), fallbacks and open-type
   labels all come from `ShellManifest`. The only local string operations are
   the contract's bounded `archiveBase` / `selectionBase` substitutions.
   No archive/format/command business table exists in the Swift sources.
3. **Strict fail-closed policy**: the policy is a non-sensitive JSON string in
   the shared App Group `UserDefaults` key `policy` (the extension only
   reads it; it never writes). Missing, corrupt, over 4096 UTF-8 bytes,
   duplicate-key, unknown-field, null, wrong-type, invalid-language,
   legacy-without-`legacyExtras`, unknown/duplicate command ID, or
   `manifestVersion` mismatch means **no menu**; no defaults are guessed.
   JSON whitespace counts against the 4096-byte budget; trailing non-whitespace
   is rejected.
4. **Token only, never authorization**: an enabled menu action constructs the
   compact UTF-8 JSON request `{v:1,surface:"mac.finder",command,paths}`
   (plus `params:{openType}` only for `archive.openWith`), encodes it as
   unpadded base64url and opens `mygozip://run?t=<token>` with
   `NSWorkspace`. `cwd` is omitted; the extension never guesses it.
   Enforced pre-emit limits match the contract: token ≤ 24000 ASCII,
   payload ≤ 18000 bytes, 1..512 paths, ≤ 4096 bytes per path, ≤ 16384 bytes
   total. The selection is never truncated or silently reduced; an
   unrepresentable selection that has an applicable command shows one disabled
   `MyGoZip` message instead, and an action-time failure shows a clear alert.
   The token does **not** authorize anything: the app must decode it with the
   Go codec and run the same registry `Resolve` / `Plan` / gates /
   confirmation path, and remains the authority on selection, capabilities and
   paths. The extension never works on archives, never reads or asks for
   passwords, never runs a shell/command line, and has no network code.
5. **Non-default Open With materials**: `macos-document-types.json` is copied
   unchanged into the companion manifest. Every document type is
   `CFBundleTypeRole=Viewer` + `LSHandlerRank=Alternate`; known system UTIs
   use `LSItemContentTypes`, other formats fall back to simple lowercase
   `CFBundleTypeExtensions`. There is no `LSHandlerRank=Default`, no
   exported/imported UTI declaration, and no MyGo `fileAssociations` or global
   `urlSchemes` entry. No default handler is claimed or changed; the
   extension and these materials do not call `LSSetDefault*` or write
   LaunchServices state.

## Volume monitoring and the FileProvider limitation

`FIFinderSyncController.directoryURLs` is set to the root filesystem `/`
plus every other user-visible **local** mount root
(`mountedVolumeURLs` with `.skipHiddenVolumes`, filtered by
`volumeIsLocal`; network volumes are excluded; duplicates are removed).
Mount / unmount notifications on `NSWorkspace.shared.notificationCenter`
recompute the set.

Finder Sync does not cross filesystem boundaries, so each volume root must be
listed. **FileProvider-backed locations (iCloud Drive, synced Desktop and
Documents, and similar) may never show a Finder Sync menu at all**, regardless
of this list. Hidden system volumes are not monitored. This is a platform
limitation disclosed here, not worked around; a real Finder matrix on macOS
13+ Intel/Apple Silicon is still required before claiming Finder menu
coverage. No uninstall-cleanup UI or LaunchServices cleanup is implemented in
this task (out of scope; see task-146/94 ownership).

## Build

Ad-hoc fixture build (only for compile/sign verification; clearly marked
`UNVERIFIED_FIXTURE.txt`, App Group `group.com.mygozip.app.fixture-unverified`):

```sh
native/shell/macos/build-macos-shell.sh --fixture-dev
```

Production-material build (requires a real configured App Group; missing,
placeholder or fixture-looking values are rejected before anything is built):

```sh
MYGOZIP_APP_GROUP='<real app group from the signing/config owner>' \
  native/shell/macos/build-macos-shell.sh
```

`MYGOZIP_VERSION` may override the version (default `0.1.0`). `python3`
(standard library only) is required by the shared output-directory guard;
the materials generator already required it.
Outputs default to `tmp/macos-finder-extension/build[-fixture]/`. `--out` must
stay lexically under `tmp/macos-finder-extension/`: `.`/`..` segments, double
slashes, the tmp root itself and paths outside it are rejected before any
filesystem access. The lexical check is **not** symlink protection. The
remaining relative path is then walked and created one component at a time
from the physical repository root with `openat(2)` `O_NOFOLLOW | O_DIRECTORY`
and `mkdirat(2)` (an embedded `python3` helper in `shell-common.sh`). Any
existing symlink in `tmp`, `tmp/macos-finder-extension` or a component below
it is refused before anything is created through it: a refusal creates or
writes nothing at the symlink target and, for a symlink component, nothing at
all. Validation and creation use directory descriptors, so no symlink is
followed while the output directory is resolved. Later build/material writes
use the returned physical path, so this guard does not defend against a
same-user process racing that path after the resolver returns. The build never
touches an installed app, the release `dist/` bundle, or any dd9 bundle.

Each architecture is compiled with
`-parse-as-library -target <arch>-apple-macos13.0 -module-name MyGoZipFinder`
and linked with `-Xlinker -e -Xlinker _NSExtensionMain`, then combined with
`lipo`. The bundle is signed ad-hoc with its own entitlements
(`codesign --sign - --entitlements ...`), verified with
`codesign --verify --strict`, and checked for both slices, `minos 13.0`,
the `NSExtensionMain` entry point, the `FinderSyncExtension` class symbol,
embedded sandbox/App Group entitlements and the absence of `get-task-allow`.
Bundle id is `com.mygozip.app.finder`; principal class is
`MyGoZipFinder.FinderSyncExtension`.

**The result is ad-hoc only.** A future packaging owner re-signs the appex
nested with the app identity (MyGo `macos.extensions`); no Developer ID,
notarization, Team ID or provisioning profile is generated or claimed here.
Entitlement presence is not proof of App Group authorization. App Group
runtime, Finder Sync election/loading, real Finder menus and real Open With
behavior are **not verified**. No `pluginkit`, `lsregister`, System
Settings, Finder reload or default-handler action is performed.

## Materials for the future config owner

```sh
MYGOZIP_APP_GROUP='<real app group>' MYGOZIP_APPEX_PATH='/path/to/MyGoZipFinder.appex' \
  native/shell/macos/generate-macos-materials.sh
# Fixture-only validation material:
native/shell/macos/generate-macos-materials.sh --fixture-dev
```

The companion manifest (`mygo.macos.companion.json`) contains
`macos.infoPlist.CFBundleDocumentTypes` (verbatim generated fragment),
`macos.infoPlist.CFBundleURLTypes` (single `mygozip` scheme),
`macos.extensions[0].path`, the `appGroup` value and the generated
`manifestVersion`. It is **not** a `mygo.config.ts`. The future owner
merges `macos.infoPlist` / `macos.extensions` into the config, gives the app
the same App Group entitlement, and implements the `mygozip://` URL handler,
single-instance forwarding and policy writing in the main/UI slice. This task
does not edit `mygo.config.ts`, `main.go`, UI, Go adapters or generated files.

## Tests

```sh
native/shell/macos/test-macos-shell.sh             # full (requires generated files + go)
native/shell/macos/test-macos-shell.sh --unit-only # Swift unit tests + audits only
```

The full run covers:

- Swift unit tests against a private schema-matching fixture (never real
  UserDefaults or real user paths): policy acceptance/rejection (budget,
  whitespace, duplicate/unknown/null/wrong-type, language, manifest mismatch,
  legacy rules, command membership), token shape/limits/escaping/URL, menu
  groups/separators/predicates/labels/open types/messages, volume scope.
- Generated-table consumer tests (`ShellManifest` invariants and real policy /
  menu / token behavior with the actual generated table).
- Go cross-check: Swift-emitted tokens and valid/invalid policies are decoded
  with the real `internal/shellbridge` codec and `internal/integration`
  policy parser through a `go test -overlay` test (no Go source edit).
- Fixture appex build + independent lipo/codesign/vtool/symbol checks and
  materials validation (document-type, companion, Info.plist and entitlement
  invariants).
- Fail-closed negative checks: missing/placeholder/fixture App Group refused;
  output outside `tmp/macos-finder-extension/` refused before creation; missing
  generated artifacts refused; placeholder leftover refused.
- Output-path safety checks (`tests/output-path-negative.sh`): lexical escapes
  (`.`/`..`, double slash, tmp root/repo path, absolute outside) and symlink
  components (leaf, parent, multi-level parent, dangling, file, internal)
  below the tmp root are refused with exit 2 by both entry scripts; a
  symlinked `tmp` base or `tmp/macos-finder-extension` root is refused in a
  private copy of the scripts. Read-only metadata snapshots of the private
  fixtures and symlink targets are identical before and after every
  rejection, so the proof is zero changes in the targets, not merely "no
  output directory"; valid nested outputs under a real sandbox root are still
  accepted. Fixtures live only in a private `mktemp` directory and under
  `tmp/macos-finder-extension/`.
- Static audits: no registration/system-setting commands or UserDefaults
  writes in production sources/scripts, no network/keychain APIs, no private
  fixture reference in production build/sources, no real home or system log
  paths, explicit entitlement placeholder retained, no MyGo
  `fileAssociations`/`urlSchemes` in native code.

Logs are written under `tmp/macos-finder-extension/test-run/logs/`.

## Still unverified / out of scope

- Real Finder Sync loading, extension election/enablement, real Finder menu
  rendering, macOS 13+ Intel and Apple Silicon runtime behavior.
- Real App Group entitlement/provisioning, real Developer ID signing and
  notarization (only ad-hoc compile/sign verification exists).
- Real Open With lists, LaunchServices registration effects, default-handler
  preservation, and removal/cleanup behavior.
- `mygozip://` handling in the app, single-instance/argument bridge, policy
  writing, UI/settings and uninstall entry (main/UI/integration tasks).
- FileProvider locations (iCloud Drive, synced Desktop/Documents) and hidden
  system volumes; Finder Sync is not a general-purpose menu API.
- Real user acceptance with OS input (the host was locked during this work;
  no CUA/OS input was performed).
