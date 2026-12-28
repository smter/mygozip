package integrationmac

// Platform is the stable platform namespace recorded in the ownership log.
const Platform = "darwin"

// Stable identities of the self app bundle and its embedded Finder Sync
// extension. No caller-supplied identifier is accepted for these.
const (
	AppBundleIdentifier       = "com.mygozip.app"
	ExtensionBundleIdentifier = "com.mygozip.app.finder"
	ExtensionBundleName       = "MyGoZipFinder.appex"
	ExtensionExecutableName   = "MyGoZipFinder"
	ExtensionRelativePath     = "Contents/PlugIns/" + ExtensionBundleName
	ExtensionPointIdentifier  = "com.apple.FinderSync"
	ExtensionPrincipalClass   = "MyGoZipFinder.FinderSyncExtension"
)

// ManifestSourceDocument names the generated self document whose payload
// hash is the manifest version. The version is never hardcoded here: Config
// carries the trusted generated wrapper bytes, and New parses the wrapper,
// recomputes the SHA-256 of its exact payload bytes, and rejects a mismatch.
// Regenerating the manifest therefore changes the runtime value without a
// stale literal in this package; tests bind Config.Manifest to the bytes of
// this document.
const ManifestSourceDocument = "native/shell/generated/shell-menu.json"

// Owned item identifiers and values (Component is always contextMenu).
// Item values are canonical, non-secret strings; the ownership log stores
// only their fingerprints.
const (
	PolicyItemID   = "policy"
	ElectionItemID = "election"
	ElectionUse    = "use"
)

// Shared container keys. The native Finder Sync extension reads only the
// UserDefaults suite key "policy". The self marker key is written next to
// it by this adapter and is never read by native code; it lets the adapter
// prove a policy write was made by this app before an update or delete.
const (
	PolicyDefaultsKey     = "policy"
	SelfMarkerDefaultsKey = "mygozip.integration.self"
	SelfMarkerValue       = AppBundleIdentifier
)

// Component modes reported through integration.ComponentInfo.Mode.
const (
	ModeOpenWithStaticAlternate = "launchservices.staticAlternate"
	ModeFinderSync              = "finderSync"
)

// Stable reason codes reported through ComponentInfo.Blocked and Notes.
const (
	ReasonSelfBundleUnsafe          = "selfBundleUnsafe"
	ReasonAppexInvalid              = "appexInvalid"
	ReasonTrustedSigningMissing     = "trustedSigningMissing"
	ReasonAppGroupMissing           = "appGroupMissing"
	ReasonAppGroupFormat            = "appGroupFormat"
	ReasonAppGroupUnauthorized      = "appGroupUnauthorized"
	ReasonAppGroupContainerMissing  = "appGroupContainerMissing"
	ReasonAppGroupContainerUnsafe   = "appGroupContainerUnsafe"
	ReasonFinderSyncSDKUnavailable  = "finderSyncSDKUnavailable"
	ReasonExtensionNotRegistered    = "extensionNotRegistered"
	ReasonExtensionIdentityConflict = "extensionIdentityConflict"
	ReasonObservationFailed         = "observationFailed"
)

// Stable informational notes.
const (
	ReasonStaticOpenWith              = "staticOpenWith"
	ReasonOpenWithDefaultFound        = "openWithDefaultFound"
	ReasonDefaultHandlerUntouched     = "defaultHandlerUntouched"
	ReasonFinderSyncLoadingUnknown    = "finderSyncLoadingUnknown"
	ReasonFinderSyncFileProviderLimit = "finderSyncFileProviderLimit"
	ReasonCleanupExplicitEntry        = "cleanupExplicitEntryRequired"
	ReasonNoFullDiskAccess            = "noFullDiskAccessException"
	ReasonUnsupportedPlatform         = "unsupportedPlatform"
	ReasonPolicyVisibilityUnverified  = "policyVisibilityUnverified"
	ReasonMacOSVersionUnverified      = "macOSVersionMatrixUnverified"
)

// Fixed absolute system binaries. Only these binaries are ever executed, with
// the exact argument shapes accepted by validateFixedCommand.
const (
	pluginkitBinary  = "/usr/bin/pluginkit"
	lsregisterBinary = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
	codesignBinary   = "/usr/bin/codesign"
	plutilBinary     = "/usr/bin/plutil"
	defaultsBinary   = "/usr/bin/defaults"
)
