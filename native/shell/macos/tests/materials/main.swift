import Foundation

// Validator for the macOS generated Open With / bridge materials and the built
// extension bundle metadata. It reads only files passed on the command line.

var passed = 0
var failures: [String] = []

func check(_ condition: Bool, _ message: String) {
    if condition {
        passed += 1
    } else {
        failures.append(message)
        print("FAIL: \(message)")
    }
}

func fail(_ message: String) -> Never {
    print("FAIL: \(message)")
    exit(1)
}

func loadJSON(_ path: String, _ what: String) -> Any {
    guard let data = FileManager.default.contents(atPath: path) else { fail("cannot read \(what): \(path)") }
    do {
        return try JSONSerialization.jsonObject(with: data, options: [])
    } catch {
        fail("\(what) is not valid JSON: \(error)")
    }
}

func loadPlist(_ path: String, _ what: String) -> [String: Any] {
    guard let data = FileManager.default.contents(atPath: path) else { fail("cannot read \(what): \(path)") }
    do {
        guard let value = try PropertyListSerialization.propertyList(from: data, options: [], format: nil) as? [String: Any] else {
            fail("\(what) root is not a dictionary")
        }
        return value
    } catch {
        fail("\(what) is not a valid property list: \(error)")
    }
}

func canonicalJSON(_ value: Any) -> Data {
    return (try? JSONSerialization.data(withJSONObject: value, options: [.sortedKeys])) ?? Data()
}

func findKeyValues(_ value: Any, key: String, into results: inout [String]) {
    if let dict = value as? [String: Any] {
        for (name, child) in dict {
            if name == key, let text = child as? String {
                results.append(text)
            }
            findKeyValues(child, key: key, into: &results)
        }
    } else if let array = value as? [Any] {
        for child in array {
            findKeyValues(child, key: key, into: &results)
        }
    }
}

func containsKey(_ value: Any, key: String) -> Bool {
    if let dict = value as? [String: Any] {
        if dict[key] != nil { return true }
        return dict.values.contains { containsKey($0, key: key) }
    }
    if let array = value as? [Any] {
        return array.contains { containsKey($0, key: key) }
    }
    return false
}

var documentTypesPath: String?
var companionPath: String?
var appexInfoPath: String?
var entitlementsPath: String?
var appGroup: String?
var shellMenuPath: String?

var index = 1
let arguments = CommandLine.arguments
while index < arguments.count {
    let flag = arguments[index]
    func nextValue() -> String {
        index += 1
        guard index < arguments.count else { fail("missing value for \(flag)") }
        return arguments[index]
    }
    switch flag {
    case "--document-types": documentTypesPath = nextValue()
    case "--companion": companionPath = nextValue()
    case "--appex-info": appexInfoPath = nextValue()
    case "--entitlements": entitlementsPath = nextValue()
    case "--app-group": appGroup = nextValue()
    case "--shell-menu": shellMenuPath = nextValue()
    default: fail("unknown argument: \(flag)")
    }
    index += 1
}

guard let documentTypesPath = documentTypesPath,
      let companionPath = companionPath,
      let appexInfoPath = appexInfoPath,
      let entitlementsPath = entitlementsPath,
      let appGroup = appGroup else {
    fail("usage: ValidateMaterials --document-types P --companion P --appex-info P --entitlements P --app-group V [--shell-menu P]")
}

let fixtureGroup = "group.com.mygozip.app.fixture-unverified"
let broadUTIs: Set<String> = [
    "public.item", "public.data", "public.content", "public.archive", "public.composite-content",
    "public.disk-image", "public.executable", "public.folder", "public.directory", "public.text",
    "public.image", "public.source-code",
]
let allowedDocumentKeys: Set<String> = [
    "CFBundleTypeName", "CFBundleTypeRole", "LSHandlerRank", "LSItemContentTypes", "CFBundleTypeExtensions",
]

// ---- Document types ----
let documentRoot = loadJSON(documentTypesPath, "macos-document-types.json") as? [String: Any] ?? [:]
check(Set(documentRoot.keys) == ["CFBundleDocumentTypes"], "document types root has exactly CFBundleDocumentTypes")
let documents = documentRoot["CFBundleDocumentTypes"] as? [[String: Any]] ?? []
check(!documents.isEmpty, "document types are not empty")
check(containsKey(documentRoot, key: "UTExportedTypeDeclarations") == false, "document types do not export UTIs")
check(containsKey(documentRoot, key: "UTImportedTypeDeclarations") == false, "document types do not import UTIs")
check(containsKey(documentRoot, key: "fileAssociations") == false, "document types do not use fileAssociations")

var seenNames = Set<String>()
var seenUTIs = Set<String>()
var seenExtensions = Set<String>()
var utiCount = 0
var extensionOnlyCount = 0
for (offset, document) in documents.enumerated() {
    let whereName = "CFBundleDocumentTypes[\(offset)]"
    check(Set(document.keys).isSubset(of: allowedDocumentKeys), "\(whereName) has only supported keys")
    let name = document["CFBundleTypeName"] as? String ?? ""
    check(!name.isEmpty, "\(whereName) has a CFBundleTypeName")
    check(seenNames.insert(name).inserted, "\(whereName) CFBundleTypeName is unique")
    check(document["CFBundleTypeRole"] as? String == "Viewer", "\(whereName) role is Viewer")
    check(document["LSHandlerRank"] as? String == "Alternate", "\(whereName) rank is Alternate")
    let hasUTIs = document["LSItemContentTypes"] != nil
    let hasExtensions = document["CFBundleTypeExtensions"] != nil
    check(hasUTIs != hasExtensions, "\(whereName) uses exactly one of UTIs or extensions")
    if hasUTIs {
        let utis = document["LSItemContentTypes"] as? [String] ?? []
        check(!utis.isEmpty, "\(whereName) has non-empty LSiItemContentTypes")
        for uti in utis {
            check(!uti.isEmpty && !broadUTIs.contains(uti), "\(whereName) UTI is specific: \(uti)")
            check(seenUTIs.insert(uti).inserted, "\(whereName) UTI is unique")
            utiCount += 1
        }
    }
    if hasExtensions {
        let extensions = document["CFBundleTypeExtensions"] as? [String] ?? []
        check(!extensions.isEmpty, "\(whereName) has non-empty CFBundleTypeExtensions")
        for item in extensions {
            let valid = item.range(of: "^[a-z0-9]+$", options: .regularExpression) != nil
            check(valid, "\(whereName) extension is lowercase/simple: \(item)")
            check(seenExtensions.insert(item).inserted, "\(whereName) extension is unique")
            extensionOnlyCount += 1
        }
    }
}
check(utiCount > 0, "document types cover the known system UTI path")
check(extensionOnlyCount > 0, "document types cover the extension fallback path")

// ---- Companion manifest ----
let companion = loadJSON(companionPath, "companion manifest") as? [String: Any] ?? [:]
check(companion["schema"] as? String == "mygozip.macos-integration-companion", "companion schema")
check(companion["schemaVersion"] as? Int == 1, "companion schemaVersion")
let fixtureDev = companion["fixtureDev"] as? Bool
check(fixtureDev != nil, "companion declares fixtureDev")
let manifestVersion = companion["manifestVersion"] as? String ?? ""
check(manifestVersion.range(of: "^sha256:[0-9a-f]{64}$", options: .regularExpression) != nil, "companion manifestVersion is sha256:<64 hex>")
if let shellMenuPath = shellMenuPath {
    let shellMenu = loadJSON(shellMenuPath, "shell-menu.json") as? [String: Any] ?? [:]
    check(shellMenu["manifestVersion"] as? String == manifestVersion, "companion manifestVersion matches shell-menu.json")
}
check(companion["appGroup"] as? String == appGroup, "companion appGroup matches the expected value")
if fixtureDev == true {
    check(appGroup == fixtureGroup, "fixture material uses the explicit fixture app group")
} else {
    check(!appGroup.contains("${") && !appGroup.lowercased().contains("fixture") && !appGroup.lowercased().contains("placeholder") && !appGroup.lowercased().contains("example"), "production material uses a real configured app group")
}
for forbidden in ["fileAssociations", "urlSchemes", "UTExportedTypeDeclarations", "UTImportedTypeDeclarations"] {
    check(containsKey(companion, key: forbidden) == false, "companion has no \(forbidden) key")
}
var handlerRanks: [String] = []
findKeyValues(companion, key: "LSHandlerRank", into: &handlerRanks)
check(!handlerRanks.contains("Default"), "companion never declares LSHandlerRank Default")
check(handlerRanks.allSatisfy { $0 == "Alternate" } && !handlerRanks.isEmpty, "all companion handler ranks are Alternate")

let macos = companion["macos"] as? [String: Any] ?? [:]
let infoPlist = macos["infoPlist"] as? [String: Any] ?? [:]
let companionDocuments = infoPlist["CFBundleDocumentTypes"] ?? []
check(canonicalJSON(companionDocuments) == canonicalJSON(documents), "companion document types equal the generated fragment")
let urlTypes = infoPlist["CFBundleURLTypes"] as? [[String: Any]] ?? []
var schemes: [String] = []
for entry in urlTypes {
    schemes.append(contentsOf: entry["CFBundleURLSchemes"] as? [String] ?? [])
    if let role = entry["CFBundleTypeRole"] as? String {
        check(role == "Viewer", "URL type role is Viewer")
    }
    if let name = entry["CFBundleURLName"] as? String {
        check(!name.isEmpty, "URL type name is non-empty")
    }
}
check(schemes == ["mygozip"], "companion declares exactly the mygozip URL scheme")
let extensions = macos["extensions"] as? [[String: Any]] ?? []
check(extensions.count == 1, "companion declares one app extension")
let appexPath = extensions.first?["path"] as? String ?? ""
check(!appexPath.isEmpty, "companion appex path is non-empty")
if fixtureDev != true {
    check(!appexPath.contains("${"), "production companion appex path is a real path")
}

// ---- Appex Info.plist ----
let info = loadPlist(appexInfoPath, "appex Info.plist")
check(info["CFBundleIdentifier"] as? String == "com.mygozip.app.finder", "appex bundle identifier is com.mygozip.app.finder")
check((info["CFBundleIdentifier"] as? String ?? "").hasPrefix("com.mygozip.app."), "appex identifier starts with the app identifier and a dot")
check(info["CFBundleExecutable"] as? String == "MyGoZipFinder", "appex executable name")
check(info["CFBundlePackageType"] as? String == "XPC!", "appex package type XPC!")
check(info["CFBundleShortVersionString"] as? String == info["CFBundleVersion"] as? String, "appex versions are set and equal")
check(info["LSMinimumSystemVersion"] as? String == "13.0", "appex minimum system version 13.0")
check(info["LSUIElement"] as? Bool == true, "appex is a UI element")
let extensionInfo = info["NSExtension"] as? [String: Any] ?? [:]
check(extensionInfo["NSExtensionPointIdentifier"] as? String == "com.apple.FinderSync", "appex extension point is FinderSync")
check(extensionInfo["NSExtensionPrincipalClass"] as? String == "MyGoZipFinder.FinderSyncExtension", "appex principal class is module-qualified")
let infoText = String(decoding: (try? Data(contentsOf: URL(fileURLWithPath: appexInfoPath))) ?? Data(), as: UTF8.self)
check(!infoText.contains("com.apple.security"), "appex Info.plist has no entitlements keys")
check(!infoText.contains("${"), "appex Info.plist has no template placeholders")

// ---- Entitlements ----
let entitlements = loadPlist(entitlementsPath, "entitlements")
let expectedEntitlementKeys: Set<String> = [
    "com.apple.security.app-sandbox",
    "com.apple.security.application-groups",
    "com.apple.security.files.user-selected.read-only",
]
check(Set(entitlements.keys) == expectedEntitlementKeys, "entitlements contain only sandbox, app group and user-selected read-only")
check(entitlements["com.apple.security.app-sandbox"] as? Bool == true, "App Sandbox entitlement is enabled")
check(entitlements["com.apple.security.files.user-selected.read-only"] as? Bool == true, "user-selected read-only entitlement is enabled")
check(entitlements["com.apple.security.application-groups"] as? [String] == [appGroup], "entitlements contain exactly the expected App Group")
check(entitlements["com.apple.security.get-task-allow"] == nil, "no get-task-allow entitlement")
for key in entitlements.keys {
    check(!key.hasPrefix("com.apple.security.temporary-exception"), "no temporary exception entitlement")
    check(key != "com.apple.security.files.all", "no full-disk entitlement")
    check(!key.hasPrefix("com.apple.security.network"), "no network entitlement")
}

print("materials validation: \(passed) passed, \(failures.count) failed; documents=\(documents.count) utis=\(utiCount) extensionOnly=\(extensionOnlyCount)")
if !failures.isEmpty {
    exit(1)
}
exit(0)
