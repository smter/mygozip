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
// A symbolic link target is checked in its raw traversal order against the
// current target tree. Each existing component before the final one must be a
// real directory opened without following links, and an existing final entry
// may not be a link or reparse point. A missing component makes the link
// dangling, except that a later ".." is rejected when it would depend on how
// the missing path is created (for example by a link published later in the
// same commit); the stored target text is never rewritten.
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
//   - A symlink commit rejects a target path that currently resolves through
//     or to a link or reparse point, but a same-user process can replace a
//     target component after that check.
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
