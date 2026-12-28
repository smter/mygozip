import Foundation

// Consumer-side validation against the real generated Swift table
// (native/shell/generated/ShellCommands.generated.swift). This is compiled
// only when the generated artifacts are present; it emits valid tokens and a
// policy for the Go codec cross-check.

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

func checkEqual<T: Equatable>(_ actual: T, _ expected: T, _ message: String) {
    if actual == expected {
        passed += 1
    } else {
        failures.append(message)
        print("FAIL: \(message)\n  expected: \(expected)\n  actual:   \(actual)")
    }
}

let expectedIDs = [
    "archive.open", "archive.test",
    "archive.extract", "archive.extract.here", "archive.extract.smart", "archive.extract.to",
    "archive.create", "archive.create.7z", "archive.create.zip",
    "archive.create.andShare", "archive.create.7z.andShare", "archive.create.zip.andShare",
    "archive.hash.crc32", "archive.hash.crc64", "archive.hash.sha1", "archive.hash.sha256", "archive.hash.all",
    "archive.openWith", "archive.hash.sha256ToFile", "archive.test.checksum",
]
let expectedLegacy: Set<String> = ["archive.openWith", "archive.hash.sha256ToFile", "archive.test.checksum"]
let modernIDs = ShellManifest.commands.filter { !$0.legacyOnly }.map { $0.id }
let allIDs = ShellManifest.commands.map { $0.id }

check(ShellManifest.manifestVersion.range(of: "^sha256:[0-9a-f]{64}$", options: .regularExpression) != nil, "generated manifestVersion is sha256:<64 hex>")
check(ShellManifest.commands.count == 20, "generated table has 20 commands")
checkEqual(allIDs, expectedIDs, "generated commands are the 20 allowlisted IDs in order")
checkEqual(Set(allIDs).count, 20, "generated command IDs are unique")
checkEqual(ShellManifest.commands.filter { $0.legacyOnly }.map { $0.id }, ["archive.openWith", "archive.hash.sha256ToFile", "archive.test.checksum"], "exactly 3 legacy-only commands")
checkEqual(Set(ShellManifest.commands.filter { $0.legacyOnly }.map { $0.id }), expectedLegacy, "legacy set matches")
checkEqual(ShellManifest.commands.map { $0.order }, Array(1...20), "command orders are 1..20 in table order")

let groupIDs = Set(ShellManifest.groups.map { $0.id })
check(groupIDs.count == ShellManifest.groups.count, "group IDs are unique")
checkEqual(ShellManifest.groups.map { $0.order }, ShellManifest.groups.map { $0.order }.sorted(), "groups are ordered")
for command in ShellManifest.commands {
    check(groupIDs.contains(command.group), "command \(command.id) references a generated group")
    check(!command.label.en.isEmpty && !command.label.zhHans.isEmpty, "command \(command.id) has both labels")
    if command.labelArgument == .none {
        check(!command.label.en.contains("%s") && !command.label.zhHans.contains("%s"), "command \(command.id) without argument has no placeholder")
    } else {
        check(command.label.en.components(separatedBy: "%s").count == 2, "command \(command.id) en label has exactly one %s")
        check(command.label.zhHans.components(separatedBy: "%s").count == 2, "command \(command.id) zh-Hans label has exactly one %s")
        check(!command.labelFallback.en.isEmpty && !command.labelFallback.zhHans.isEmpty, "command \(command.id) has both fallbacks")
    }
    if command.id == "archive.openWith" {
        check(command.params == .openType, "openWith uses the openType parameter schema")
    } else {
        check(command.params == .none, "command \(command.id) takes no params")
    }
}
for group in ShellManifest.groups {
    check(!group.label.en.isEmpty && !group.label.zhHans.isEmpty, "group \(group.id) has both labels")
    check(ShellManifest.commands.contains { $0.group == group.id }, "group \(group.id) has commands")
}
check(ShellManifest.surfaces.contains { $0.id == "mac.finder" && $0.legacyExtrasAllowed }, "mac.finder surface allows legacy extras with the policy flag")
check(ShellManifest.openTypes.map { $0.value } == ["", "*", "#", "#:e", "7z", "zip", "cab", "rar"], "openTypes are the 8 catalog values in order")
checkEqual(ShellManifest.openTypes.map { $0.verified }, [true, false, false, false, true, true, true, true], "openTypes verified flags distinguish static metadata")
for openType in ShellManifest.openTypes {
    check(!openType.label.en.isEmpty && !openType.label.zhHans.isEmpty, "openType \(openType.value) has both labels")
}
check(ShellManifest.readableExtensions.count >= 15, "readable extensions cover the readable formats")
var seenExtensions = Set<String>()
for extensionName in ShellManifest.readableExtensions {
    check(extensionName.range(of: "^[a-z0-9]+$", options: .regularExpression) != nil, "readable extension is simple lowercase: \(extensionName)")
    check(seenExtensions.insert(extensionName).inserted, "readable extension is unique: \(extensionName)")
}
for required in ["7z", "zip", "gz", "tgz", "bz2", "tbz2", "xz", "txz", "tar", "wim", "rar", "zst", "br", "brotli", "tbr", "lz4", "lz5", "liz"] {
    check(seenExtensions.contains(required), "readable extensions include \(required)")
}
check(ShellManifest.documentTypes.allSatisfy { $0.role == "Viewer" && $0.handlerRank == "Alternate" && $0.catalogReadable && $0.runtimeGated }, "documentTypes are all Viewer/Alternate/readable/runtime-gated")
check(ShellManifest.documentTypes.contains { $0.uti != nil }, "documentTypes include known system UTIs")
check(ShellManifest.documentTypes.contains { $0.uti == nil && !$0.extensions.isEmpty }, "documentTypes include extension-only fallbacks")
let fixtureArchive = ShellSelectionItem(path: "/MyGoZipFixture/report.7z", isDirectory: false)

func policy(legacy: Bool, ids: [String], language: String = "en") -> String {
    let idText = ids.map { "\"\($0)\"" }.joined(separator: ",")
    return "{\"v\":1,\"manifestVersion\":\"\(ShellManifest.manifestVersion)\",\"language\":\"\(language)\",\"legacyExtras\":\(legacy),\"commandIDs\":[\(idText)]}"
}

func topLevelIDs(_ entries: [ShellMenuEntry]) -> [String] {
    entries.compactMap { entry in
        switch entry {
        case .action(_, _, let id, _): return id
        case .submenu(_, _, _): return "archive.openWith"
        case .separator, .message: return nil
        }
    }
}

func title(_ id: String, _ entries: [ShellMenuEntry]) -> String? {
    for entry in entries {
        if case .action(let title, _, let commandID, _) = entry, commandID == id { return title }
        if case .submenu(let title, _, _) = entry, id == "archive.openWith" { return title }
    }
    return nil
}

// Default policy: 17 non-legacy commands.
do {
    let parsed = try ShellPolicyParser.parse(Data(policy(legacy: false, ids: modernIDs).utf8))
    checkEqual(parsed.commandIDs, modernIDs, "generated default policy parses the 17 modern IDs")
    let entries = ShellMenuBuilder.build(selection: [fixtureArchive], policy: parsed)
    checkEqual(topLevelIDs(entries ?? []), modernIDs, "generated table menu shows the 17 modern commands for one archive")
    checkEqual(title("archive.open", entries ?? []), ShellManifest.commands.first { $0.id == "archive.open" }?.label.en, "generated open label")
} catch {
    check(false, "generated default policy rejected: \(error)")
}

// Legacy policy: all 20.
do {
    let parsed = try ShellPolicyParser.parse(Data(policy(legacy: true, ids: allIDs, language: "zh-Hans").utf8))
    let entries = ShellMenuBuilder.build(selection: [fixtureArchive], policy: parsed) ?? []
    checkEqual(topLevelIDs(entries), allIDs, "generated table menu shows all 20 with legacyExtras")
    checkEqual(entries.filter { $0 == .separator }.count, 4, "generated table menu has 4 group separators")
    if case .submenu(let submenuTitle, let enabled, let children)? = entries.first(where: { if case .submenu = $0 { return true } else { return false } }) {
        checkEqual(children.count, 8, "generated openWith submenu has 8 entries")
        check(enabled, "generated openWith submenu enabled")
        checkEqual(submenuTitle, ShellManifest.commands.first { $0.id == "archive.openWith" }?.label.zhHans, "generated zh-Hans openWith submenu title")
        let childEnabled: [Bool] = children.map { if case .action(_, let enabled, _, _) = $0 { return enabled } else { return false } }
        checkEqual(childEnabled, [true, false, false, false, true, true, true, true], "generated openWith children follow static verified flags")
    } else {
        check(false, "generated openWith submenu present")
    }
    checkEqual(title("archive.create.7z", entries), "添加到“report.7z”", "generated selectionBase template")
    checkEqual(title("archive.extract.to", entries), "解压到“report”文件夹", "generated archiveBase template")
    checkEqual(title("archive.open", entries), "打开归档…", "generated zh-Hans label")
} catch {
    check(false, "generated legacy policy rejected: \(error)")
}

// legacyExtras true with only the modern IDs remains valid and adds nothing.
do {
    let parsed = try ShellPolicyParser.parse(Data(policy(legacy: true, ids: modernIDs).utf8))
    let entries = ShellMenuBuilder.build(selection: [fixtureArchive], policy: parsed) ?? []
    checkEqual(topLevelIDs(entries), modernIDs, "legacyExtras alone does not add commands")
} catch {
    check(false, "modern policy with legacyExtras accepted: \(error)")
}

// Manifest mismatch is rejected by the strict parser.
do {
    _ = try ShellPolicyParser.parse(Data(policy(legacy: false, ids: modernIDs).replacingOccurrences(of: ShellManifest.manifestVersion, with: "sha256:" + String(repeating: "d", count: 64)).utf8))
    check(false, "manifest mismatch rejected")
} catch let error as ShellPolicyError {
    check(error == .manifestMismatch, "manifest mismatch is rejected as manifestMismatch")
} catch {
    check(false, "manifest mismatch rejected with unexpected error \(error)")
}

// Every allowlisted command must produce a token the app can decode.
var allTokens: [String] = []
for command in ShellManifest.commands {
    let openType: String? = command.params == .openType ? "7z" : nil
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: command.id, paths: [fixtureArchive.path], openType: openType)) {
        allTokens.append(token)
        passed += 1
    } else {
        check(false, "generated command \(command.id) encodes a token")
    }
}
checkEqual(allTokens.count, 20, "all 20 commands encode tokens")
do {
    _ = try ShellToken.encode(ShellTokenRequest(commandID: "archive.openWith", paths: [fixtureArchive.path], openType: "*"))
    check(false, "unverified generated openType is not forwarded")
} catch let error as ShellTokenError {
    check(error == .unverifiedOpenType, "unverified generated openType is not forwarded")
} catch {
    check(false, "unverified generated openType error kind")
}

if let directory = ProcessInfo.processInfo.environment["SHELL_GENERATED_VECTORS_DIR"], !directory.isEmpty {
    try? FileManager.default.createDirectory(atPath: directory, withIntermediateDirectories: true)
    for (index, token) in allTokens.enumerated() {
        try? Data(token.utf8).write(to: URL(fileURLWithPath: directory + "/valid-token-gen-\(String(format: "%02d", index)).txt"))
    }
    let policyText = policy(legacy: true, ids: allIDs, language: "zh-Hans")
    try? Data(policyText.utf8).write(to: URL(fileURLWithPath: directory + "/valid-policy-gen-00.json"))
}

print("generated-table results: \(passed) passed, \(failures.count) failed")
if !failures.isEmpty {
    exit(1)
}
exit(0)
