// Package integrationwin implements the Windows per-user system integration
// adapter for internal/integration.
//
// The adapter owns only these per-user (HKCU) surfaces:
//
//   - Open With candidates: a product ProgID under
//     HKCU\Software\Classes\com.mygozip.app.<ext>, its DefaultIcon and
//     shell\open\command values, and a zero-length REG_NONE value named
//     after the ProgID under HKCU\Software\Classes\.<ext>\OpenWithProgids.
//     It never writes the default value of a .<ext> key, never touches
//     UserChoice, never calls a "set default application" API, never deletes
//     the shared .<ext> or OpenWithProgids parent keys or other applications'
//     values, and never enumerates Software\Classes (no all-classes scan).
//
//   - Windows 10 legacy IContextMenu COM registration: the stable legacy
//     CLSID's InprocServer32 values plus the product's entries under
//     Software\Classes\*\shellex\ContextMenuHandlers\MyGoZip and
//     Software\Classes\Directory\shellex\ContextMenuHandlers\MyGoZip.
//     The DLL is only referenced; the adapter never invokes DllRegisterServer,
//     regsvr32, or any self-registration entry point, and it validates the
//     DLL's PE machine against the native Explorer architecture (an x64 DLL is
//     rejected on native ARM64 Windows even when this process is emulated x64).
//
//   - Windows 11 modern IExplorerCommand through a per-user signed sparse MSIX.
//     The signed artifact, its publisher and version, and the external
//     location are validated before deployment and the installed package is
//     re-read afterwards. Deployment uses a fixed system executable
//     (X:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe), a fixed
//     script passed with -EncodedCommand (UTF-16LE base64), and strict JSON on
//     stdin. No shell, command line string concatenation, ExecutionPolicy
//     bypass, or certificate installation is performed. There is no legacy
//     fallback on Windows 11 when the signed package prerequisite is missing.
//
//   - The non-sensitive shell policy REG_SZ value
//     HKCU\Software\MyGoZip\Integration\Policy containing the canonical
//     JSON produced by integration.ResolvePolicy / integration.MarshalPolicy.
//
//   - Adapter-owned OpenWith discovery metadata (never integration Items):
//     one REG_SZ marker value per written extension under the fixed own key
//     Software\MyGoZip\Integration\OpenWith (value name is the extension),
//     plus the redundant OpenWithIndex REG_SZ list in the same key. Markers
//     are written before the index and before the first own value for an
//     extension; the index is written only when absent or valid and is never
//     overwritten while corrupt. Obsolete own values from an older generated
//     manifest stay discoverable through the markers even when the index is
//     missing, partial, or corrupt (and vice versa), so a fresh adapter over
//     the same state directory can still delete them. Metadata is removed
//     only after the last own OpenWith value is gone and is re-read and
//     compared before deletion; corrupt/foreign metadata is preserved. If
//     own values are visible while their marker metadata is missing, or if
//     the marker key/index cannot be read completely, observation is
//     incomplete: Inspect returns ErrObservation (wrapping) and Info reports
//     the OpenWith blocker openWithMetadataIncomplete, so the core cannot
//     release ownership claims for keys it cannot see. Corrupt index and
//     orphan metadata (no live values) are reported as Info notes, and
//     index-only metadata never makes OpenWith appear enabled.
//
//     The integration core supplies a sorted, read-only copy of the strictly
//     loaded owned-state item IDs before every actual Inspect (Inspect, Plan,
//     PlanCleanup, and every Apply re-verification) through the optional
//     KnownOwnedInspector capability: InspectWithKnownOwned(ctx, known). The
//     adapter copies/validates only its own fixed OpenWith path shapes; hints
//     are never ownership, never values, and never cause writes. Concurrent
//     Managers sharing one Adapter each pass their own hints (no shared
//     mutable hint state), so discovery cannot be lost by another Manager's
//     call. This keeps obsolete extensions observable even after total loss of
//     both markers and index. Hints only shape discovery; the core's stored
//     fingerprint and compare-and-swap checks still decide every claim.
//
//     Inspect reads only self paths: the fixed product ProgID and
//     handler/CLSID/policy/marker/index keys, the product-named value under
//     .<ext>\OpenWithProgids, and the installed product package. The only
//     value-name enumeration is on the fixed own marker key, guarded at
//     runtime; no subkey enumeration and no Software\Classes scan exists.
//     Inspect never reads extension default values, UserChoice, or foreign
//     values.
//
// # Fixed script evidence
//
// The Authenticode and Appx cmdlets used by the fixed scripts are documented
// by Microsoft:
//   - CryptoAPI Tools lists .appx/.msix/.appxbundle/.msixbundle as supported
//     by Authenticode (https://learn.microsoft.com/en-us/windows/win32/seccrypto/cryptography-tools).
//   - Get-AuthenticodeSignature provides a -LiteralPath form and is the
//     documented way to inspect an MSIX package signature
//     (https://learn.microsoft.com/en-us/powershell/module/microsoft.powershell.security/get-authenticodeSignature
//     and https://learn.microsoft.com/en-us/windows/msix/msix-troubleshooting-guide).
//   - Add-AppxPackage documents the -Path and -ExternalLocation parameters and
//     Get-AppxPackage/Remove-AppxPackage are the documented package query and
//     removal cmdlets
//     (https://learn.microsoft.com/en-us/powershell/module/appx/add-appxpackage).
//
// Those cmdlets are exercised only through injected fakes in tests; no test
// runs PowerShell against a real package, and no test treats a fixture as a
// real signed package. A real signature status is only ever produced by
// Windows itself.
//
// # No global transaction
//
// Windows offers no multi-key transaction and no compare-and-swap for a
// registry value. Every item mutation is a single registry value write or
// delete (or an Appx deployment call); the compare against the required
// precondition and the write are separate OS operations. Under the core's
// cooperative user lock this leaves a narrow race window in which another
// process can change the value between the comparison and the write. The
// adapter does not pretend otherwise: it re-reads the value after every
// mutation and only reports success when the observed live state matches the
// requested item. The core lock is a coordination mechanism, not an OS
// sandbox, and a third party that ignores it is never "claimed" by the
// adapter. Mutate returns integration.ErrPrecondition without writing when the
// precondition does not match, and returns a plain error (no attribution
// proof) whenever a failed call leaves an observation that cannot be proven to
// be the adapter's own exact result. Only when a failed call leaves exactly
// the requested item does it return integration.PartialMutationError with
// Residual copied from the real observed item; an empty/missing/ambiguous
// observation is never wrapped in a boolean-only attestation. See
// internal/integration/adapter.go for how the core treats these proofs.
//
// # Unverified platform boundary
//
// Tests in this repository use only injected registry, process, file, and
// system abstractions (or temporary directories). They never write the real
// registry, never call Add-AppxPackage/Remove-AppxPackage, never install a
// certificate, and never modify a user profile. The Windows production wiring
// is compile-verified and reviewable here; real Windows 10/11 x64 and ARM64
// behavior, real Explorer menu rendering, trusted package deployment, and
// real HKCU state remain unverified hard gates owned by later real-machine
// verification. The installed artifact, package identity/publisher/version,
// and shell DLL are all derived only from the caller-trusted install root and
// build configuration; never from a shell token, user input, or scan.
package integrationwin
