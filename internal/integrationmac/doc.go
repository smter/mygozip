// Package integrationmac implements the macOS integration.Adapter for MyGoZip.
//
// It is a thin, typed boundary over three read-only observations and two
// owned items:
//
//   - Open With is a static CFBundleDocumentTypes declaration in the app
//     bundle (CFBundleTypeRole=Viewer, LSHandlerRank=Alternate). It is
//     reported as a read-only component; it cannot be toggled at runtime and
//     this adapter never writes a default handler, LSSetDefault*, duti, or
//     the user preferences domain.
//   - The Finder Sync extension (com.mygozip.app.finder, embedded at
//     Contents/PlugIns/MyGoZipFinder.appex) is represented by two owned
//     items: the shared App Group policy UserDefaults key "policy" and the
//     PlugInKit user election ("use"). Applying creates/updates those items
//     after explicit confirmation; disabling/cleanup removes them and runs
//     the fixed unregister commands.
//   - PlugInKit is queried with the documented "pluginkit -m -A -D -v -i"
//     matching mode; its verbose election prefix is parsed strictly and any
//     unrecognized line, count mismatch, duplicate, or foreign path fails
//     closed instead of guessing. The private PlugInKit API is not used.
//     An election is not proof that Finder loaded the extension; loading is
//     not claimed.
//
// Production commands use fixed absolute system binaries with a fixed
// argument allowlist and no shell. Tests inject fake runners, stores, and
// signature readers and never execute pluginkit, lsregister, defaults or
// codesign against the real system. The package never kills or restarts
// Finder, never uses System Events/AppleScript, never requests Full Disk
// Access or temporary sandbox exceptions, and never unregisters or edits a
// bundle that is not the configured self bundle.
//
// The OS has no compare-and-set transaction for these state items: every
// mutation re-reads the live state before and after the command, and the
// report discloses the narrow check-to-command race window. The only guards
// on a production policy write are the bundle identity check, the self
// marker key in the App Group preferences file, and the ownership-log
// fingerprint enforced by internal/integration; they are not an OS sandbox.
package integrationmac
