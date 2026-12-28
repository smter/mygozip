# Pinned runtime shell-format metadata

This directory is the committed, public input for `cmd/shellmanifest`. It is
not a runtime probe result for any user archive and it does not register
anything with the operating system.

## Files

- `capabilities.json`: exact stdout of `engine-worker --dump-capabilities`
  from a private, verified production runtime (82 formats / 36 codecs / 47
  hashers). Only public metadata is kept: format names, simple extensions,
  read/update/hash/external flags, codec names/flags and hasher names/digest
  sizes. There are no paths, credentials, timestamps or user data.
- `provenance.json`: schema `mygozip.runtime-shell-source` v1. It binds the
  exact snapshot bytes and counts to the upstream source pins
  (`native/worker/manifest_source.json`), the pinned patch files under
  `native/patches/`, and the four runtime artifacts (worker binary plus
  `NanaZip.Core.so`, `NanaZip.ZS.Codecs.so`, `NanaZip.Codecs.so`) by sha256
  and byte length. It contains no build time, host path or absolute path.

## Rebuild and refresh

The private worker binary, native modules and build manifest are not
committed. Build the production runtime from the pinned source in a private
workspace using `native/scripts/build-macos.sh` (the production profile is
82 formats / 36 codecs / 47 hashers; WOF, Windows Storage Spaces and SxS are
compiled out or never registered). Then, from the repository root:

1. Put the private worker and modules in a directory with `bin/` and
   `engine-build.json` beside it.
2. Run `bin/engine-worker --dump-capabilities --module-dir bin > native/shell/runtime/capabilities.json`
   from that private module directory (redirect to this repository's
   `native/shell/runtime/capabilities.json`).
3. Refresh `provenance.json`: copy the upstream, dependency and patch pins
   from `native/worker/manifest_source.json` after confirming they still
   match the committed source manifest, record the new snapshot sha256 and
   format/codec/hasher counts, and copy the sha256/bytes of the four runtime
   artifacts from the trusted `engine-build.json`. Do not copy build-time,
   toolchain strings or other machine-specific fields.
4. Run `go run ./cmd/shellmanifest` to regenerate the five files in
   `native/shell/generated/`; run `go run ./cmd/shellmanifest -check` to
   verify they are committed and current.

The generator verifies the snapshot sha256/counts, the manifest sha256,
upstream/dependency/patch pins, the actual sha256 of every pinned patch file,
and the production registration list (all 15 registered Codecs handlers
present and readable, no not-yet handler present). It never executes the
worker or any other external program.

The artifact pins in `provenance.json` describe the private, previously
verified 82-format production worker used to produce this exact snapshot
(kept outside the repository; not committed). A fresh rebuild of the same
pinned upstream source can produce distinct worker/Core artifact hashes even
though the `--dump-capabilities` bytes, upstream/dependency/patch pins and
registration flags stay identical; the build-tool rebuild test checks that
distinction explicitly.

## Build-tool re-verification against the private worker

`MYGOZIP_RUNTIME_WORKER_DIR=/path/to/private/runtime go test -count=1 ./cmd/shellmanifest -run TestPinnedRuntimeWorkerDumpAndBuildPins`
runs the private `engine-worker --dump-capabilities`, compares its stdout
bytes with the committed `capabilities.json`, and checks the four artifact
hashes, the source pins and the embedded capability snapshot against
`engine-build.json` and `native/worker/manifest_source.json`. The older
Core-only baseline profile (63 formats / 26 codecs / 17 hashers) is checked
separately with `MYGOZIP_RUNTIME_BASE63_WORKER_DIR=/path/to/private/base63`;
it shares the same upstream pins but predates the Codecs module and is not
the production snapshot.

## Metadata semantics

- `canExtract` comes from the worker's format flags: on macOS the engine sets
  it when the registered handler has a `CreateInArchive` factory (and forces
  it for external module handlers that create through the Core module's
  `CreateObject`); the Windows Core adapter sets it for every registered
  handler. It means the runtime advertises a read/open handler, not that a
  particular archive extracts successfully and not that every file inside is
  extractable.
- The shell metadata's default handler profile is read-only. A handler that
  reports `canUpdate` is not turned into a write association claim.
- Every valid simple extension claimed by several handlers is kept as a
  candidate set (`candidateFormats`), registered once by MyGoZip: in a static
  alias owner's document type when one owns the token, otherwise in the
  shared extension document type. The generator does not pick the first
  handler or claim the extension is unambiguous; the App probes candidates
  for the actual archive.
- RAR and RAR5 share the `.rar`/`.r00` extension bucket. RAR does not use
  the third-party `com.rarlab.rar-archive` UTI as an Apple system type; only
  the six Apple-declared types (7z, zip, gzip, bzip2, xz, tar) use
  `LSItemContentTypes`, and every other format uses extension fallback.
- Only syntactically invalid simple tokens (for example `.tar` with a leading
  dot or `~.swf`) are rejected and reported with `invalid-simple-token`;
  `.tar` is already covered by the static `tar` alias. All rejected entries
  remain visible in `shell-menu.json`'s runtime report.
- The older private baseline worker directory used during task-169
  verification is explicitly a baseline source (not committed and not the
  production snapshot).