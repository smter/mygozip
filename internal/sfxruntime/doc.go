// Package sfxruntime implements the self-contained Windows self-extracting
// archive (SFX) runtime host: it reads its own executable as a strict
// mygozip.sfx.manifest.v1 container, verifies the embedded worker/Core
// resources against the manifest, materializes them into a private per-run
// OS temporary directory protected for the current user and SYSTEM, streams
// the 7z payload out of itself, and delegates extraction to the SFX-only
// read+extract engine (Engine.Plan/Run over SafeFS staging).
//
// Trust boundary: structural/hash checks only detect corruption and
// self-consistency; they are not publisher authentication. Only an
// Authenticode signature over the final assembled EXE (applied after the
// payload, manifest and footer are in place) can authenticate the file, and
// this package never verifies or claims a trust chain. The private temporary
// directory DACL and handle-relative writes are application-level guards,
// not an OS sandbox. The host never executes extracted content, never opens
// it automatically, never writes persistent AppData or the registry, and
// never accepts command-line options that could bypass the UI or overwrite
// confirmation.
//
// The package is platform-neutral except for the private temporary directory,
// process liveness and singleton primitives, which are implemented per OS so
// the pure container/resource/state-machine logic can be tested on a macOS
// host. The product host is Windows-only; the real extraction engine requires
// the SFX-only enginehost entry point (task-208) and is injected through
// Options.OpenEngine.
package sfxruntime
