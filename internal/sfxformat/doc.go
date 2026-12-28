// Package sfxformat implements the pure, versioned container format for
// MyGoZip self-extracting archives (SFX). It does not decode 7z archives,
// execute anything, inspect OS trust or touch the filesystem.
//
// Layout (single file):
//
//	[host PE image][7z payload][UTF-8 manifest][112-byte footer][0..7 zero pad][optional Authenticode table]
//
// The host PE must be an unsigned PE32+ executable with no overlay. After a
// container is assembled, an external Authenticode signer may append an
// attribute certificate table and update the PE checksum and Security
// Directory entry. The footer is therefore located from the certificate
// table front when a certificate table is present, and from EOF only for an
// unsigned container.
//
// Runtime resources (worker, NanaZip.Core.dll, support DLLs, licenses) are
// embedded inside the host PE prefix (for example with Go go:embed). The
// manifest only describes their names, roles, sizes and SHA-256 digests for
// the runtime host to compare against its own embedded files; this package
// never adds a separate resource blob to the container.
//
// Digests in this format provide integrity/consistency checking only. They
// are not authentication and must never be presented as a signature. Only
// an operating-system-verified signature over the final assembled file can
// establish publisher trust; that verification belongs to the caller.
package sfxformat
