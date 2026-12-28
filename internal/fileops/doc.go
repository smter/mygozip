// Package fileops implements the filesystem side of MyGoZip's file management
// commands as a deep module: create directory/file, copy, move, rename, trash,
// and permanent delete. It is independent of the archive engine and of the UI;
// the command registry and dual-pane UI call it later.
//
// # Interface
//
// A caller builds a [Request] with absolute paths and a conflict policy, calls
// [Service.Plan] to get an immutable [Plan], calls [Plan.Confirm] after the
// user reviews the plan (and supplies one [Replacement] identity for every
// existing regular file that ConflictReplace will overwrite), and then calls
// [Service.Run] with the confirmation. Every mutating Run requires a
// Confirmation; the zero value and a confirmation from another plan are
// rejected. Plan never writes and never calls the trash adapter.
//
// ConflictAsk reports conflicts and never writes; ConflictSkip leaves
// conflicting targets untouched and continues; ConflictReplace replaces only
// existing regular files after matching the exact safefs.FileIdentity from the
// plan. Directories, links, and other entries are never merged or replaced.
//
// # Trash
//
// OpTrash only moves entries through the injected [Trash] adapter. With a nil
// adapter Plan and Run return ErrUnsupported; the package never falls back to
// permanent deletion. The adapter contract requires moving the entry itself
// (not following a final symbolic link) and returning an error when the volume
// or session cannot trash it. After a nil adapter error, Run verifies the
// source no longer exists and reports ErrTrashFailed if the adapter lied.
//
// # Safety model
//
// Target writes reuse the shared safefs primitives: [safefs.OpenRoot] pins the
// target directory identity, [safefs.Root.Stage] creates a private staging
// directory inside the target root, and [safefs.Root.Commit] publishes the
// staged tree with handle-relative, no-follow checks and atomic no-replace or
// identity-confirmed replace renames. Source reads and conservative source
// deletion use the standard library's handle-relative *os.Root plus Lstat and
// os.SameFile identity checks; this package does not copy the openat/Nt guard
// code from safefs. Symbolic links are never followed: a link inside a copied
// tree is copied as a link only when its target is relative and resolves inside
// the target root (validated by safefs.ValidateOutputMapping); absolute or
// escaping links fail the plan with ErrUnsafeLink. Deleting or trashing a link
// removes the link itself and leaves its target alone.
//
// A copy or move whose target directory is inside a source directory fails
// with ErrSelfDescend. Overlapping source selections fail with ErrOverlap;
// copying or moving an entry onto itself fails with ErrSamePath; target name
// collisions (including case-folded and Unicode-normalized collisions) fail
// with ErrPathCollision. The target root must be a real directory, not a
// symbolic link or reparse point.
//
// # Honest partial results
//
// Multi-item operations are not transactions. Each item is staged, published,
// and (for move/rename) cleaned up independently. A commit can publish some
// entries before failing; [Result] reports the counts that safefs returned and
// leaves the source in place. After a move or rename publishes and its staging
// directory is cleaned successfully, the source tree is removed entry by entry
// in reverse snapshot order, verifying parent chains, identities, file
// size/mtime, link targets, and that directories are empty. Entries that
// changed or appeared after planning, entries another process removed, and
// cancellation are reported: leftovers are listed, source data is never
// silently treated as moved, and a published target is never rolled back.
// Directories are only removed when empty.
//
// Cancellation is checked before and during copy chunks, before publish, and
// between source removals. Cancelling before publish leaves the source intact
// and no target entry; a staging directory is cleaned. Cancelling after publish
// may leave both the published target and the source (listed in Leftovers) or
// a partially removed source with the exact removed counts. Run never claims a
// multi-file transaction or undo.
//
// # Known limits and non-goals
//
//   - Copy/move/rename preserve file contents and directory structure only.
//     Permissions, timestamps, ownership, hard-link identity, extended
//     attributes, ACLs, and special files are not preserved or restored; special
//     entries in a copy/move/rename source fail with ErrUnsupported. Permanent
//     delete and trash can remove special entries by unlinking them (never
//     following them).
//   - On Windows, safefs does not create symbolic links, so copying, moving, or
//     renaming a source tree that contains a safe relative link fails with
//     ErrUnsupported at staging; deleting or trashing a link still removes the
//     link itself. safefs reports a Windows reparse-point target as OutputOther
//     while this package classifies source links through os.Lstat. Only
//     cross-compilation and Wine simulation were exercised for Windows, not a
//     real Windows machine or NTFS junction matrix.
//   - Renaming to a spelling that resolves to the same entry on a
//     case-insensitive or normalization-insensitive filesystem (for example
//     "foo" to "FOO") is refused with ErrSamePath instead of being performed
//     through a path-based rename that would not have an atomic no-replace
//     publication. Ordinary renames to absent or different confirmed targets
//     work.
//   - Trash takes an absolute path at the adapter boundary. The source parent
//     and entry are identity-verified immediately before the call and the
//     parent once more afterward; an external replacement in the adapter's
//     window is the adapter's/OS's responsibility and is not claimed solved.
//   - Same-user processes can replace filesystem objects between a final check
//     and a rename or unlink; like safefs, this package does not claim an OS
//     sandbox. It never re-resolves components through symlinks or reparse
//     points and it uses atomic no-replace publication for new targets.
//   - A directory target is created or reused by safefs.Commit's directory
//     publication. The top-level target is rechecked immediately before commit;
//     a concurrent same-named directory created in the final window could
//     receive fresh files, but existing files are never overwritten (NoOverwrite)
//     and source data is not deleted unless the whole item published and the
//     source snapshot still matches.
//   - No metadata, ADS, split/combine, link creation, properties/comments,
//     external view/edit/diff, version control, or archive-internal
//     archive.modify.* behavior is implemented here. Those menu intents remain
//     separate work and must not be reported as complete because this package
//     exists. The package also does not connect to the real platform trash
//     adapter; that connection is a later integration step.
//   - Real cross-volume movement is the same copy-to-target-stage, publish, then
//     delete-source path as same-volume movement. No separate cross-volume
//     branch exists; a real second-device test is only meaningful on a machine
//     with a second writable device and is not faked here.
package fileops
