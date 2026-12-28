// Package integration owns the platform-independent planning, ownership,
// confirmation, locking, verification, and per-item rollback core for
// MyGoZip system integration (Open With and file-manager context menus).
//
// The package is a deep module. Platform code implements the typed [Adapter]
// boundary (Windows registry/COM/sparse-package items, macOS Finder Sync
// extension election and policy); the core never hardcodes a registry path,
// package name, extension id, or platform command. This unit ships the core
// and tests with an in-memory fake adapter only; it performs no real OS
// registration, package install, or uninstall.
//
// # Operations
//
// [Manager.Inspect] and [Manager.Plan]/[Manager.PlanCleanup] are pure
// read-only operations. They do not create the state directory, take a lock,
// or call Adapter.Mutate. [Manager.Apply] and [Manager.Cleanup] require a
// [Confirmation] with Explicit=true bound to a plan digest; they recompute the
// plan under the mutation lock and reject a stale digest before touching
// anything. A plan binds the desired configuration, adapter info
// (platform/manifestVersion/components), ownership snapshot, steps, warnings,
// and blockers.
//
// Per-component state is reported independently for Open With and the context
// menu: off, unsupported, blocked (a precondition such as a signing identity
// is missing), read-only (a static bundle declaration such as macOS Alternate
// Open With), applied, partial, or needsReapply. ComponentState carries
// Active, ReadOnly, NeedsReapply, Mode, and typed Reasons. On macOS, static
// Open With is read-only and cannot be fully turned off by a runtime switch;
// cleanup reports a non-blocking notRemovedReadOnly warning because removing
// the app bundle removes it. Finder Sync is the main context-menu route with
// real-machine gates, and cleanup is an explicit entry (no claim that dragging
// the app to the trash auto-cleans system records). On Windows 11, the modern
// menu requires a trusted signed sparse MSIX; an adapter reports that missing
// precondition as Blocked with a stable reason, and the core does not register
// or overwrite anything for a blocked/unavailable component. Blocked/unsupported
// components never receive new or updated items, but removal of already owned
// matching items remains possible during cleanup.
//
// # Ownership, drift, and non-atomicity
//
// The ownership log lives at <StateDir>/integration-state.json (mode 0600 in
// a directory the core creates/restricts to 0700 on Unix) and records only
// component/id/SHA-256 fingerprint claims plus app/manifest/desired/audit
// metadata. It never stores item values, paths, passwords, or other secrets;
// tests assert item values are absent. The log is an audit/drift-detection
// record; the authoritative applied state is a fresh Adapter.Inspect.
//
// A plan only touches an item when it is claimed in the ownership log and the
// live value still matches the recorded fingerprint. Items changed outside
// MyGoZip or present but unowned are preserved, reported in Blockers/Warnings,
// and their ownership claim is released; a stale plan is rejected. Apply
// verifies every step by re-Inspecting, and on a failed/cancelled step rolls
// back only the steps verified in this run, in reverse order, with
// cancellation detached. Rollback also checks preconditions, so a third-party
// change during rollback is preserved and reported as a rollback failure. If
// rollback leaves residual owned items, the ownership log records them with
// current metadata so a later Cleanup can remove them (subject to the same
// fingerprint check). Cleanup keeps successful deletes when another item fails
// or the operation is cancelled so a retry can finish. There is deliberately
// no global cross-item or cross-component atomic transaction, and a process
// crash between a verified mutation and the end-of-operation state write can
// leave an unowned item that is reported as a conflict rather than silently
// taken over.
//
// When Apply cannot persist the updated ownership log (for example, the state
// file identity changed externally during the operation), it does not leave
// unrecorded writes behind: it rolls back the applied steps and reports both
// failures. Cleanup cannot undo successful deletions on a persistence failure;
// it reports the error and leaves the external state document untouched.
//
// # Locking and cancellation
//
// Apply and Cleanup serialize in-process (one operation per Manager) and
// across processes through <StateDir>/integration.lock (flock on Unix,
// LockFileEx on Windows) honoring context cancellation while waiting. The lock
// is a user-level coordination mechanism, not a security boundary against
// hostile same-user processes. Inspect and Plan do not take the mutation lock.
// Cancellation during Apply triggers the reverse per-item rollback; cancellation
// during Cleanup stops before the next step and keeps completed deletions.
// Context cancellation is detached only for rollback, post-operation
// inspection, and reconciliation so a cancelled operation still reports and
// restores accurately.
//
// # State file safety
//
// State is written atomically: a fresh exclusive temporary file (0600,
// O_NOFOLLOW, fsynced) is renamed over the old file only after checking the
// old file's recorded identity (a new state file is published with a
// no-replace link), then the directory is fsynced and the result re-verified.
// The state directory is opened as a no-follow directory handle; state and
// lock files are opened/created with no-follow; the directory identity is
// pinned for the operation on Unix and verified on Windows. Symlinks,
// reparse points, directories/non-regular state files, non-private permissions
// (group/other bits on Unix), oversized documents, duplicate JSON keys,
// unknown fields, null required/optional fields, wrong types, unsupported
// schema versions, and malformed entries are rejected (ErrStateUnsafe,
// ErrStateInsecure, ErrStateTooLarge, ErrStateCorrupt). The dedicated state
// package reuses safefs.FileIdentity and its identity-confirmed replace
// semantics; safefs Stage/Commit is not used because staged files are 0644
// and this is a single private 0600 file rather than a directory tree. safefs
// itself is not modified.
//
// # Policy
//
// The non-sensitive shell policy JSON shared with native extensions is
// defined in policy.go: [Policy], [ResolvePolicy], [ParsePolicy],
// [MarshalPolicy]. Adapters resolve it with ResolvePolicy and store its
// canonical JSON as an owned context-menu policy item; native extensions only
// read and validate it fail-closed. See tmp/system-integration-core/CONTRACT.md
// (temporary design contract) for the wire contract shared with native owners.
package integration
