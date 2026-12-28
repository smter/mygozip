// Package safefs performs handle-relative file writes and staging commits
// for MyGoZip.
//
// The module keeps one copy of the path-safety rules for archive extraction
// and file operations. A [Root] pins a target directory with an open handle
// and records its identity. [Root.Stage] creates a private staging directory
// below that root. Callers write only [RelativePath] values below the stage
// handle; [Root.Commit] validates the staged tree against an approved
// [OutputMappingFile] list and moves each regular file or symlink into the
// target tree with no path-string lookup between the check and the write.
// A stage can also be read back through [Stage.Inspect], [Stage.Entries], and
// [Stage.OpenRead] with the same no-follow, root-relative rules.
//
// # Security boundary
//
// Every directory lookup after the root is opened uses an already-open parent
// handle and rejects symlinks, junctions, and other reparse points. Commit
// never follows a staged link or an existing target link. The default
// overwrite policy is no overwrite: commit publishes through an atomic
// no-replace rename and returns [ErrExists] instead of replacing an existing
// entry. Replacing an existing regular file requires an explicit
// [OverwriteConfirmed] intent; commit checks the target's recorded identity
// immediately before the atomic replace and returns [ErrPathChanged] when the
// target is missing, is no longer a regular file, or has a different identity.
//
// A symbolic link target is resolved in raw traversal order against the
// existing target tree plus an immutable index of every approved link in the
// same commit. Existing components are inspected and opened without following
// links; an existing component may not be a link or reparse point. When the
// walk reaches an approved link path, that link's raw target is resolved from
// the link's parent and the remaining components continue from the result.
// Missing components make the link dangling unless followed by ".."; a missing
// component that a later ".." would depend on fails closed. Planned link
// cycles, chains deeper than 31 links, or resolutions beyond the per-link or
// per-batch expansion budget are rejected. All approved links are validated as
// one batch before any link is published, so archive order cannot make a link
// look safe only until a later link is created; links are then published with
// dependencies first. Planned link paths that already exist, existing links or
// reparse points in a parent or target position, and files used as parent
// components reject the batch. The stored target text is never rewritten.
//
// This is application-layer protection, not an OS sandbox. A same-user
// process can still write anywhere that user can write. Three limits follow
// from POSIX and Windows filesystem APIs and are not claimed away:
//   - Parent components created during commit are created inside the pinned
//     root handle but have no preflight identity to compare, so replacing an
//     existing real directory with another real directory below the same root
//     is not detected; replacing it with a link or reparse point is rejected.
//   - Identity verification of an overwritten target happens before the
//     atomic rename. A replacement in the final instant between that check
//     and rename cannot be made conditional by these platform APIs.
//   - The link graph is validated once before any link is published and links
//     are then published in dependency order, but a same-user process can
//     replace target components or create entries after that check.
//
// # Platform support
//
// Darwin and Linux use openat/fstatat/renameatx_np or renameat2 with
// O_NOFOLLOW directory traversal. Windows uses NtCreateFile with
// RootDirectory handles, rejects reparse points on every directory open, and
// renames through NtSetInformationFile with a parent root handle.
// Symlink creation is supported on Darwin and Linux only; Windows returns
// [ErrUnsupported]. Other platforms return [ErrUnsupported].
//
// On Unix, a staging directory is mode 0700 and staged files use 0644; created
// target directories use 0755, subject to the process umask. On Windows, a
// staging directory and every descendant created through a staging handle are
// created with an initial protected DACL that grants full control to the
// current token user and SYSTEM (directories with OI|CI inheritance), so the
// target directory's ACL is not inherited into staging. If that descriptor
// cannot be built, staging creation fails with [ErrUnsupported] instead of
// creating an inheriting directory. Files published from staging keep the
// staging DACL because commit renames the staged object; restoring target
// ACLs is metadata restoration and is not part of this unit.
//
// Permissions, timestamps, ownership, and other metadata restoration are not
// part of this unit beyond the staging protections above.
package safefs
