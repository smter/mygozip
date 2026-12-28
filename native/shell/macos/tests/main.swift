import Foundation

// Unit tests for the pure Finder Sync core. Run against the private test
// fixture table (tests/fixtures/ShellCommands.fixture.swift), never against
// real user data or real UserDefaults suites.

var passedCount = 0
var failedCount = 0
var failureNames: [String] = []

func expect(_ condition: Bool, _ name: String) {
    if condition {
        passedCount += 1
    } else {
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name)")
    }
}

func expectEqual<T: Equatable>(_ actual: T, _ expected: T, _ name: String) {
    if actual == expected {
        passedCount += 1
    } else {
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name)\n  expected: \(expected)\n  actual:   \(actual)")
    }
}

func expectPolicyRejected(_ data: String, _ name: String, expected: ShellPolicyError? = nil) {
    do {
        _ = try ShellPolicyParser.parse(Data(data.utf8))
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name) — unexpectedly accepted")
    } catch let error as ShellPolicyError {
        if let expected = expected, error != expected {
            failedCount += 1
            failureNames.append(name)
            print("FAIL: \(name) — expected \(expected), got \(error)")
        } else {
            passedCount += 1
        }
    } catch {
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name) — unexpected error \(error)")
    }
}

func expectTokenRejected(_ request: ShellTokenRequest, _ expected: ShellTokenError, _ name: String) {
    do {
        _ = try ShellToken.encode(request)
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name) — unexpectedly accepted")
    } catch let error as ShellTokenError {
        if error == expected {
            passedCount += 1
        } else {
            failedCount += 1
            failureNames.append(name)
            print("FAIL: \(name) — expected \(expected), got \(error)")
        }
    } catch {
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name) — unexpected error \(error)")
    }
}

let fixtureManifest = ShellManifest.manifestVersion
let default17IDs = [
    "archive.open", "archive.test",
    "archive.extract", "archive.extract.here", "archive.extract.smart", "archive.extract.to",
    "archive.create", "archive.create.7z", "archive.create.zip",
    "archive.create.andShare", "archive.create.7z.andShare", "archive.create.zip.andShare",
    "archive.hash.crc32", "archive.hash.crc64", "archive.hash.sha1", "archive.hash.sha256", "archive.hash.all",
]
let legacy3IDs = ["archive.openWith", "archive.hash.sha256ToFile", "archive.test.checksum"]
let all20IDs = default17IDs + legacy3IDs

func policyJSON(
    manifest: String = ShellManifest.manifestVersion,
    language: String = "en",
    legacy: Bool = false,
    ids: [String] = default17IDs,
    v: String = "1"
) -> String {
    let idText = ids.map { "\"\($0)\"" }.joined(separator: ",")
    return "{\"v\":\(v),\"manifestVersion\":\"\(manifest)\",\"language\":\"\(language)\",\"legacyExtras\":\(legacy),\"commandIDs\":[\(idText)]}"
}

func parsePolicy(_ text: String) -> ShellPolicy {
    return try! ShellPolicyParser.parse(Data(text.utf8))
}

func expectPolicyAccepted(_ text: String, _ name: String) {
    do {
        _ = try ShellPolicyParser.parse(Data(text.utf8))
        passedCount += 1
    } catch {
        failedCount += 1
        failureNames.append(name)
        print("FAIL: \(name) — rejected with \(error)")
    }
}

func base64URLDecode(_ token: String) -> Data? {
    var text = token.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
    while text.count % 4 != 0 { text += "=" }
    return Data(base64Encoded: text)
}

func topLevelIDs(_ entries: [ShellMenuEntry]) -> [String] {
    entries.compactMap { entry in
        switch entry {
        case .action(_, _, let commandID, _):
            return commandID
        case .submenu(_, _, _):
            return "archive.openWith"
        case .separator, .message:
            return nil
        }
    }
}

func title(for commandID: String, in entries: [ShellMenuEntry]) -> String? {
    for entry in entries {
        switch entry {
        case .action(let title, _, let id, _) where id == commandID:
            return title
        case .submenu(let title, _, _) where commandID == "archive.openWith":
            return title
        default:
            continue
        }
    }
    return nil
}

func action(for commandID: String, openType: String, in entries: [ShellMenuEntry]) -> ShellMenuEntry? {
    for entry in entries {
        if case .submenu(_, _, let children) = entry, commandID == "archive.openWith" {
            for child in children {
                if case .action(_, _, _, let value) = child, value == openType {
                    return child
                }
            }
        }
    }
    return nil
}

// MARK: - Policy tests

func testPolicy() {
    expectPolicyAccepted(policyJSON(), "policy: 17 default commands")
    let parsedDefault = parsePolicy(policyJSON())
    expectEqual(parsedDefault.commandIDs, default17IDs, "policy: 17 IDs preserved in order")
    expectEqual(parsedDefault.language, .en, "policy: English language")
    expectEqual(parsedDefault.legacyExtras, false, "policy: legacyExtras default")
    expectEqual(parsedDefault.manifestVersion, fixtureManifest, "policy: manifest version")

    expectPolicyAccepted(policyJSON(language: "zh-Hans", legacy: true, ids: all20IDs), "policy: zh-Hans with all 20")
    let parsed20 = parsePolicy(policyJSON(language: "zh-Hans", legacy: true, ids: all20IDs))
    expectEqual(parsed20.language, .zhHans, "policy: zh-Hans parsed")
    expectEqual(parsed20.commandIDs.count, 20, "policy: all 20 listed")
    expectPolicyAccepted(policyJSON(legacy: true, ids: legacy3IDs), "policy: explicit legacy-only with legacyExtras")
    expectPolicyAccepted(policyJSON(ids: ["archive.hash.sha256"]), "policy: explicit subset")

    // Whitespace counts against the 4096-byte budget and trailing whitespace is
    // accepted; any non-whitespace trailing data is not.
    expectPolicyAccepted(policyJSON() + " \n\t\r", "policy: trailing whitespace accepted")
    expectPolicyRejected(policyJSON() + "x", "policy: trailing non-whitespace rejected", expected: .malformed)
    expectPolicyRejected(policyJSON() + "\u{00A0}", "policy: non-JSON whitespace rejected", expected: .malformed)
    let compact = policyJSON()
    let pad = 4096 - compact.count
    expect(pad > 0, "policy: fixture compact document fits the budget")
    let padded = "{" + String(repeating: " ", count: pad) + compact.dropFirst()
    expectEqual(padded.utf8.count, 4096, "policy: padded document is exactly 4096 bytes")
    expectPolicyAccepted(padded, "policy: 4096-byte document with whitespace accepted")
    let oversized = "{" + String(repeating: " ", count: pad + 1) + compact.dropFirst()
    expectRejected4097(oversized)

    expectPolicyRejected("", "policy: empty rejected", expected: .malformed)
    expectPolicyRejected("not json", "policy: non-JSON rejected", expected: .malformed)
    expectPolicyRejected("[]", "policy: top-level array rejected", expected: .malformed)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"v\":1", with: "\"v\":1,\"v\":1"), "policy: duplicate key rejected", expected: .duplicateField)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "}", with: ",\"extra\":1}"), "policy: unknown field rejected", expected: .unknownField)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"language\":\"en\",", with: ""), "policy: missing language rejected", expected: .missingField)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"legacyExtras\":false", with: "\"legacyExtras\":null"), "policy: null legacyExtras rejected", expected: .invalidLegacyExtras)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"manifestVersion\":\"\(fixtureManifest)\"", with: "\"manifestVersion\":null"), "policy: null manifestVersion rejected", expected: .invalidManifestVersion)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"language\":\"en\"", with: "\"language\":null"), "policy: null language rejected", expected: .invalidLanguage)
    let nullCommandIDs = policyJSON().replacingOccurrences(
        of: "\"commandIDs\":[" + default17IDs.map { "\"\($0)\"" }.joined(separator: ",") + "]",
        with: "\"commandIDs\":null"
    )
    expectPolicyRejected(nullCommandIDs, "policy: null commandIDs rejected", expected: .invalidCommandIDs)

    expectPolicyRejected(policyJSON(v: "2"), "policy: version 2 rejected", expected: .invalidVersion)
    expectPolicyRejected(policyJSON(v: "\"1\""), "policy: string version rejected", expected: .invalidVersion)
    expectPolicyRejected(policyJSON(v: "1.0"), "policy: float version rejected", expected: .invalidVersion)
    expectPolicyRejected(policyJSON(v: "01"), "policy: leading-zero version rejected", expected: .malformed)
    expectPolicyRejected(policyJSON(manifest: "sha256:" + String(repeating: "b", count: 64)), "policy: manifest mismatch rejected", expected: .manifestMismatch)
    expectPolicyRejected(policyJSON(manifest: "bad\\u0001version"), "policy: escaped control in manifest field rejected", expected: .invalidManifestVersion)
    expectPolicyRejected(policyJSON(manifest: String(repeating: "a", count: 257)), "policy: manifest longer than 256 bytes rejected", expected: .invalidManifestVersion)
    expectPolicyRejected(policyJSON(language: "fr"), "policy: unsupported language rejected", expected: .invalidLanguage)
    expectPolicyRejected(policyJSON(language: ""), "policy: empty language rejected", expected: .invalidLanguage)
    expectPolicyRejected(policyJSON(legacy: false, ids: legacy3IDs), "policy: legacy-only without legacyExtras rejected", expected: .legacyNotEnabled)
    expectPolicyRejected(policyJSON(legacy: false, ids: default17IDs + ["archive.openWith"]), "policy: mixed legacy without legacyExtras rejected", expected: .legacyNotEnabled)
    expectPolicyRejected(policyJSON(ids: []), "policy: empty commandIDs rejected", expected: .invalidCommandIDs)
    expectPolicyRejected(policyJSON(ids: ["archive.open", "archive.open"]), "policy: duplicate commandID rejected", expected: .duplicateCommand)
    expectPolicyRejected(policyJSON(ids: ["archive.open", "archive.open", "archive.open"]), "policy: duplicate commandID rejected (2)", expected: .duplicateCommand)
    expectPolicyRejected(policyJSON(ids: ["archive.open", "archive.notACommand"]), "policy: unknown commandID rejected", expected: .unknownCommand)
    expectPolicyRejected(policyJSON(ids: Array(repeating: "archive.open", count: 21)), "policy: too many commandIDs rejected", expected: .invalidCommandIDs)
    expectPolicyRejected(policyJSON(legacy: true, ids: Array(default17IDs + legacy3IDs + ["archive.open"])), "policy: 21 commandIDs rejected", expected: .invalidCommandIDs)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"legacyExtras\":false", with: "\"legacyExtras\":\"false\""), "policy: string legacyExtras rejected", expected: .invalidLegacyExtras)
    // JSON escapes decode like the Go parser.
    expectPolicyAccepted(policyJSON().replacingOccurrences(of: "\"language\":\"en\"", with: "\"language\":\"\\u0065n\""), "policy: escaped language accepted")
    expectPolicyRejected("\u{FEFF}" + policyJSON(), "policy: BOM rejected", expected: .malformed)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"manifestVersion\":\"\(fixtureManifest)\"", with: "\"manifestVersion\":\"\\u0001\""), "policy: escaped control in manifest rejected", expected: .invalidManifestVersion)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "commandIDs\":[", with: "commandIDs\":[123,"), "policy: non-string commandID rejected", expected: .invalidCommandIDs)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"v\":1", with: "\"v\":true"), "policy: boolean version rejected", expected: .invalidVersion)
    expectPolicyRejected(policyJSON().replacingOccurrences(of: "\"legacyExtras\":false", with: "\"legacyExtras\":false,\"legacyExtras\":false"), "policy: duplicate legacyExtras rejected", expected: .duplicateField)
}

func expectRejected4097(_ text: String) {
    do {
        _ = try ShellPolicyParser.parse(Data(text.utf8))
        failedCount += 1
        failureNames.append("policy: 4097-byte document rejected")
        print("FAIL: policy: 4097-byte document rejected — unexpectedly accepted")
    } catch let error as ShellPolicyError {
        if error == .tooLarge {
            passedCount += 1
        } else {
            failedCount += 1
            failureNames.append("policy: 4097-byte document rejected")
            print("FAIL: policy: 4097-byte document rejected — expected tooLarge, got \(error)")
        }
    } catch {
        failedCount += 1
        failureNames.append("policy: 4097-byte document rejected")
        print("FAIL: policy: 4097-byte document rejected — unexpected error \(error)")
    }
}

// MARK: - Token tests

func testToken() {
    let simple = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a.7z"], openType: nil))
    let payload = base64URLDecode(simple)!
    let payloadText = String(decoding: payload, as: UTF8.self)
    expectEqual(payloadText, "{\"v\":1,\"surface\":\"mac.finder\",\"command\":\"archive.open\",\"paths\":[\"/MyGoZipFixture/a.7z\"]}", "token: compact JSON shape")
    expect(!simple.contains("="), "token: no padding")
    expect(!simple.contains("+") && !simple.contains("/"), "token: base64url alphabet only")
    expect(simple.allSatisfy { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" }, "token: ASCII base64url characters")
    expectEqual(ShellToken.base64url(payload), simple, "token: canonical base64url roundtrip")
    expect(!payloadText.contains("cwd"), "token: cwd is never emitted")

    let openWith = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: "7z"))
    expect(String(decoding: base64URLDecode(openWith)!, as: UTF8.self).hasSuffix(",\"params\":{\"openType\":\"7z\"}}"), "token: openWith carries openType")
    let autoType = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: ""))
    expect(String(decoding: base64URLDecode(autoType)!, as: UTF8.self).hasSuffix(",\"params\":{\"openType\":\"\"}}"), "token: openWith automatic type")

    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a.7z"], openType: "7z"), .invalidParams, "token: params rejected for other commands")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: nil), .invalidParams, "token: openWith requires openType")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: "tar"), .invalidOpenType, "token: unknown openType rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: "*"), .unverifiedOpenType, "token: unverified openType not forwarded")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.openWith", paths: ["/MyGoZipFixture/a.7z"], openType: "#"), .unverifiedOpenType, "token: unverified # not forwarded")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.unknown", paths: ["/MyGoZipFixture/a.7z"], openType: nil), .unknownCommand, "token: unknown command rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: [], openType: nil), .noSelection, "token: empty selection rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: ["relative/a.7z"], openType: nil), .invalidPath, "token: relative path rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: [""], openType: nil), .invalidPath, "token: empty path rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a\nb"], openType: nil), .invalidPath, "token: control character in path rejected")
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a.7z", "/MyGoZipFixture/a.7z"], openType: nil), .duplicatePath, "token: duplicate path rejected")

    let tooMany = (0...512).map { "/MyGoZipFixture/p\($0)" }
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: tooMany, openType: nil), .tooManyPaths, "token: 513 paths rejected")
    let maxCount = (0..<512).map { "/p\($0)" }
    do {
        let token = try ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: maxCount, openType: nil))
        expect(token.utf8.count <= ShellManifest.maxTokenASCII, "token: 512 short paths accepted within token limit")
    } catch {
        failedCount += 1
        failureNames.append("token: 512 short paths accepted")
        print("FAIL: token: 512 short paths accepted — \(error)")
    }

    let path4096 = "/" + String(repeating: "a", count: 4095)
    do {
        _ = try ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: [path4096], openType: nil))
        passedCount += 1
    } catch {
        failedCount += 1
        failureNames.append("token: 4096-byte path accepted")
        print("FAIL: token: 4096-byte path accepted — \(error)")
    }
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: [path4096 + "a"], openType: nil), .pathTooLong, "token: 4097-byte path rejected")
    let multibyte4096 = "/" + String(repeating: "é", count: 2047) + "a"
    expectEqual(multibyte4096.utf8.count, 4096, "token: multibyte test path is 4096 bytes")
    do {
        _ = try ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: [multibyte4096], openType: nil))
        passedCount += 1
    } catch {
        failedCount += 1
        failureNames.append("token: 4096-byte multibyte path accepted")
        print("FAIL: token: 4096-byte multibyte path accepted — \(error)")
    }
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: [multibyte4096 + "a"], openType: nil), .pathTooLong, "token: 4097-byte multibyte path rejected")

    let total16384 = (0..<4).map { "/" + String(repeating: "a", count: 4094) + String($0) }
    expectEqual(total16384.reduce(0) { $0 + $1.utf8.count }, 16384, "token: total test paths are 16384 bytes")
    do {
        _ = try ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: total16384, openType: nil))
        passedCount += 1
    } catch {
        failedCount += 1
        failureNames.append("token: 16384-byte total accepted")
        print("FAIL: token: 16384-byte total accepted — \(error)")
    }
    expectTokenRejected(ShellTokenRequest(commandID: "archive.open", paths: total16384 + ["/"], openType: nil), .pathsTooLarge, "token: 16385-byte total rejected")

    // Boundary: 512 paths of 32 UTF-8 bytes = 16384 bytes and a payload that
    // stays within 18000 bytes, producing a token just below 24000 chars.
    var boundaryPaths: [String] = []
    for index in 0..<512 {
        let suffix = String(index)
        let padded = String(repeating: "0", count: 31 - suffix.count) + suffix
        boundaryPaths.append("/" + padded)
    }
    expectEqual(boundaryPaths.count, 512, "token: boundary has 512 paths")
    expectEqual(boundaryPaths.reduce(0) { $0 + $1.utf8.count }, 16384, "token: boundary total is 16384 bytes")
    do {
        let token = try ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: boundaryPaths, openType: nil))
        let payloadBytes = base64URLDecode(token)!.count
        expect(payloadBytes <= ShellManifest.maxPayloadBytes, "token: boundary payload within 18000 bytes")
        expect(token.utf8.count <= ShellManifest.maxTokenASCII, "token: boundary token within 24000 ASCII")
        expect(payloadBytes > 17000, "token: boundary exercises near-maximum payload")
    } catch {
        failedCount += 1
        failureNames.append("token: max boundary accepted")
        print("FAIL: token: max boundary accepted — \(error)")
    }

    // JSON string escaping and raw UTF-8.
    let quoted = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a\"b"], openType: nil))
    let quotedText = String(decoding: base64URLDecode(quoted)!, as: UTF8.self)
    expect(quotedText.contains("a\\\"b"), "token: quote escaped in JSON")
    let quotedObject = try! JSONSerialization.jsonObject(with: base64URLDecode(quoted)!, options: []) as! [String: Any]
    expectEqual(quotedObject["paths"] as? [String], ["/MyGoZipFixture/a\"b"], "token: escaped quote roundtrips")
    let unicodePath = "/MyGoZipFixture/归档😀"
    let unicodeToken = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: [unicodePath], openType: nil))
    let unicodeObject = try! JSONSerialization.jsonObject(with: base64URLDecode(unicodeToken)!, options: []) as! [String: Any]
    expectEqual(unicodeObject["paths"] as? [String], [unicodePath], "token: raw UTF-8 path roundtrips")
    let unicodePayload = String(decoding: base64URLDecode(unicodeToken)!, as: UTF8.self)
    expect(unicodePayload.contains("归档😀"), "token: raw UTF-8 is not escaped")
    expectEqual(unicodePayload.utf8.count, base64URLDecode(unicodeToken)!.count, "token: payload byte count is UTF-8")

    // URL construction keeps the whole opaque token as a single query value.
    let longToken = try! ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: boundaryPaths, openType: nil))
    let url = try! ShellToken.url(forToken: longToken)
    let components = URLComponents(url: url, resolvingAgainstBaseURL: false)!
    expectEqual(components.scheme, "mygozip", "url: scheme")
    expectEqual(components.host, "run", "url: host")
    expectEqual(components.queryItems?.count, 1, "url: one query item")
    expectEqual(components.queryItems?.first?.name, "t", "url: query name t")
    expectEqual(components.queryItems?.first?.value, longToken, "url: token not truncated")
    expect(url.absoluteString.hasPrefix("mygozip://run?t="), "url: canonical prefix")
    expectEqual(url.absoluteString.count, "mygozip://run?t=".count + longToken.count, "url: exact length")

    do {
        _ = try ShellToken.url(forToken: "abc=")
        failedCount += 1
        failureNames.append("url: padded token rejected")
        print("FAIL: url: padded token rejected — unexpectedly accepted")
    } catch let error as ShellTokenError {
        expect(error == .invalidURL, "url: padded token rejected with invalidURL")
    } catch {
        failedCount += 1
        failureNames.append("url: padded token rejected")
        print("FAIL: url: padded token rejected — unexpected error \(error)")
    }
}

// MARK: - Menu tests

let archiveReport = ShellSelectionItem(path: "/MyGoZipFixture/report.tar.gz", isDirectory: false)
let archiveA = ShellSelectionItem(path: "/MyGoZipFixture/folder/a.7z", isDirectory: false)
let archiveB = ShellSelectionItem(path: "/MyGoZipFixture/folder/b.zip", isDirectory: false)
let plainFile = ShellSelectionItem(path: "/MyGoZipFixture/notes.txt", isDirectory: false)
let extensionlessFile = ShellSelectionItem(path: "/MyGoZipFixture/README", isDirectory: false)
let plainDirectory = ShellSelectionItem(path: "/MyGoZipFixture/folder", isDirectory: true)

func defaultPolicy() -> ShellPolicy { return parsePolicy(policyJSON()) }
func legacyPolicy() -> ShellPolicy { return parsePolicy(policyJSON(legacy: true, ids: all20IDs)) }
func zhPolicy() -> ShellPolicy { return parsePolicy(policyJSON(language: "zh-Hans", legacy: true, ids: all20IDs)) }

func testMenu() {
    // Single archive: all 17 commands apply; grouped with separators; no legacy.
    let singleArchiveMenu = ShellMenuBuilder.build(selection: [archiveReport], policy: defaultPolicy())!
    expectEqual(topLevelIDs(singleArchiveMenu), default17IDs, "menu: all 17 commands for single archive")
    expectEqual(singleArchiveMenu.filter { $0 == .separator }.count, 3, "menu: 3 group separators for 4 visible groups")
    expect(singleArchiveMenu.first != .separator, "menu: no leading separator")
    expect(singleArchiveMenu.last != .separator, "menu: no trailing separator")
    expectEqual(title(for: "archive.extract.to", in: singleArchiveMenu), "Extract to “report.tar”", "menu: archiveBase strips one extension")
    expectEqual(title(for: "archive.create.7z", in: singleArchiveMenu), "Add to “report.tar”.7z", "menu: selectionBase single file strips one extension")
    expectEqual(title(for: "archive.open", in: singleArchiveMenu), "Open archive…", "menu: English label")
    expect(!topLevelIDs(singleArchiveMenu).contains("archive.openWith"), "menu: legacy hidden by default")

    // Legacy extras enabled adds the three legacy commands and their group.
    let legacyMenu = ShellMenuBuilder.build(selection: [archiveReport], policy: legacyPolicy())!
    expectEqual(topLevelIDs(legacyMenu), all20IDs, "menu: all 20 with legacyExtras")
    expectEqual(legacyMenu.filter { $0 == .separator }.count, 4, "menu: 4 separators for 5 groups")
    guard case .submenu(let submenuTitle, let submenuEnabled, let children)? = legacyMenu.first(where: { if case .submenu = $0 { return true } else { return false } }) else {
        failedCount += 1
        failureNames.append("menu: openWith submenu present")
        print("FAIL: menu: openWith submenu present")
        return
    }
    expectEqual(submenuTitle, "Open with type", "menu: openWith submenu title")
    expectEqual(submenuEnabled, true, "menu: openWith submenu enabled when some types are verified")
    expectEqual(children.count, 8, "menu: 8 openTypes")
    let childValues: [String?] = children.map { if case .action(_, _, _, let value) = $0 { return value } else { return nil } }
    expectEqual(childValues, ["", "*", "#", "#:e", "7z", "zip", "cab", "rar"], "menu: openTypes in catalog order")
    let childEnabled: [Bool] = children.map { if case .action(_, let enabled, _, _) = $0 { return enabled } else { return false } }
    expectEqual(childEnabled, [true, false, false, false, true, true, true, true], "menu: unverified openTypes disabled")
    expectEqual(title(for: "archive.hash.sha256ToFile", in: legacyMenu), "SHA-256 → file.sha256", "menu: legacy hash label")
    expectEqual(title(for: "archive.test.checksum", in: legacyMenu), "Checksum: Test", "menu: legacy checksum label")

    // Multiple archives: singleArchive predicates disappear; fallbacks apply.
    let multiArchiveMenu = ShellMenuBuilder.build(selection: [archiveA, archiveB], policy: legacyPolicy())!
    let multiIDs = topLevelIDs(multiArchiveMenu)
    expect(!multiIDs.contains("archive.extract.here"), "menu: extract.here hidden for multiple archives")
    expect(!multiIDs.contains("archive.openWith"), "menu: openWith hidden for multiple archives")
    expect(!multiIDs.contains("archive.hash.sha256ToFile"), "menu: single-file legacy hidden for multiple items")
    expect(multiIDs.contains("archive.extract"), "menu: extract shown for multiple archives")
    expect(multiIDs.contains("archive.test"), "menu: test shown for multiple archives")
    expectEqual(title(for: "archive.extract.to", in: multiArchiveMenu), "Extract to “multiple archives”", "menu: archiveBase fallback for multiple archives")
    expectEqual(title(for: "archive.create.7z", in: multiArchiveMenu), "Add to “folder”.7z", "menu: selectionBase parent directory for multiple items")

    // Non-archive file: archive predicates hidden, any predicates remain.
    let plainMenu = ShellMenuBuilder.build(selection: [plainFile], policy: legacyPolicy())!
    let plainIDs = topLevelIDs(plainMenu)
    expect(!plainIDs.contains("archive.test") && !plainIDs.contains("archive.extract") && !plainIDs.contains("archive.extract.here"), "menu: archive predicates hidden for plain file")
    expect(plainIDs.contains("archive.open") && plainIDs.contains("archive.create") && plainIDs.contains("archive.hash.sha256"), "menu: any predicates remain for plain file")
    expect(plainIDs.contains("archive.hash.sha256ToFile"), "menu: sha256ToFile shown for single regular file")
    expect(plainIDs.contains("archive.test.checksum"), "menu: checksum test shown for single regular file")
    expectEqual(plainMenu.filter { $0 == .separator }.count, 3, "menu: separators skip empty extract group (openTest, addShare, verify, legacy)")
    expect(plainMenu.first != .separator, "menu: no leading separator after empty extract group")

    // Single directory: only any predicates; single regular file predicates hidden.
    let directoryMenu = ShellMenuBuilder.build(selection: [plainDirectory], policy: legacyPolicy())!
    let directoryIDs = topLevelIDs(directoryMenu)
    expect(!directoryIDs.contains("archive.test") && !directoryIDs.contains("archive.extract"), "menu: directory hides archive predicates")
    expect(directoryIDs.contains("archive.open") && directoryIDs.contains("archive.create"), "menu: directory keeps any predicates")
    expect(!directoryIDs.contains("archive.hash.sha256ToFile") && !directoryIDs.contains("archive.test.checksum"), "menu: directory hides single-regular-file legacy commands")
    expectEqual(title(for: "archive.create.7z", in: directoryMenu), "Add to “folder”.7z", "menu: selectionBase uses directory name")

    // Extensionless file selectionBase.
    let extensionlessMenu = ShellMenuBuilder.build(selection: [extensionlessFile], policy: defaultPolicy())!
    expectEqual(title(for: "archive.create.zip", in: extensionlessMenu), "Add to “README”.zip", "menu: selectionBase extensionless file name")

    // Mixed selection: allArchives predicates hidden.
    let mixedMenu = ShellMenuBuilder.build(selection: [archiveA, plainFile], policy: legacyPolicy())!
    let mixedIDs = topLevelIDs(mixedMenu)
    expect(!mixedIDs.contains("archive.test") && !mixedIDs.contains("archive.extract") && !mixedIDs.contains("archive.extract.here"), "menu: mixed selection hides archive predicates")
    expect(mixedIDs.contains("archive.open") && mixedIDs.contains("archive.create"), "menu: mixed selection keeps any predicates")
    expectEqual(title(for: "archive.create.7z", in: mixedMenu), "Add to “folder”.7z", "menu: selectionBase first item's parent")

    // Parent is root: fallback instead of inventing a name.
    let rootMenu = ShellMenuBuilder.build(selection: [ShellSelectionItem(path: "/a.7z", isDirectory: false), ShellSelectionItem(path: "/b.zip", isDirectory: false)], policy: defaultPolicy())!
    expectEqual(title(for: "archive.create.7z", in: rootMenu), "Add to “Archive”.7z", "menu: selectionBase fallback for root parent")
    expectEqual(title(for: "archive.extract.to", in: rootMenu), "Extract to “multiple archives”", "menu: archiveBase fallback for root parent")

    // zh-Hans labels.
    let zhMenu = ShellMenuBuilder.build(selection: [archiveReport], policy: zhPolicy())!
    expectEqual(title(for: "archive.open", in: zhMenu), "打开归档…", "menu: zh-Hans static label")
    expectEqual(title(for: "archive.extract.to", in: zhMenu), "解压到“report.tar”文件夹", "menu: zh-Hans archiveBase label")
    expectEqual(title(for: "archive.create.7z", in: zhMenu), "添加到“report.tar”.7z", "menu: zh-Hans selectionBase label")
    expectEqual(title(for: "archive.openWith", in: zhMenu), "按类型打开", "menu: zh-Hans openWith label")
    if case .submenu(_, _, let zhChildren)? = zhMenu.first(where: { if case .submenu = $0 { return true } else { return false } }),
       case .action(let firstTitle, _, _, _) = zhChildren.first {
        expectEqual(firstTitle, "自动", "menu: zh-Hans openType label")
    } else {
        failedCount += 1
        failureNames.append("menu: zh-Hans openType label")
        print("FAIL: menu: zh-Hans openType label")
    }

    // A policy subset is filtered by the compiled table order, not policy order.
    let subset = parsePolicy(policyJSON(ids: ["archive.hash.sha256", "archive.extract.here"]))
    let subsetMenu = ShellMenuBuilder.build(selection: [archiveReport], policy: subset)!
    expectEqual(topLevelIDs(subsetMenu), ["archive.extract.here", "archive.hash.sha256"], "menu: compiled order preserved for policy subset")
    expectEqual(subsetMenu.filter { $0 == .separator }.count, 1, "menu: separator between the two visible groups")
    expect(subsetMenu.first != .separator && subsetMenu.last != .separator, "menu: no leading/trailing separator for subset")

    // Policy with only a non-matching legacy command on a non-archive: hidden.
    let onlyOpenWith = parsePolicy(policyJSON(legacy: true, ids: ["archive.openWith"]))
    expect(ShellMenuBuilder.build(selection: [plainFile], policy: onlyOpenWith) == nil, "menu: hidden when allowed commands do not match selection")
    expect(ShellMenuBuilder.build(selection: [], policy: defaultPolicy()) == nil, "menu: hidden for empty selection")
    expect(ShellMenuBuilder.build(selection: [archiveReport], policy: nil) == nil, "menu: hidden with nil policy")
    let wrongManifest = ShellPolicy(manifestVersion: "sha256:" + String(repeating: "c", count: 64), language: .en, legacyExtras: false, commandIDs: default17IDs)
    expect(ShellMenuBuilder.build(selection: [archiveReport], policy: wrongManifest) == nil, "menu: hidden on manifest mismatch")
    expect(ShellMenuBuilder.build(selection: [plainFile], policy: onlyOpenWith) == nil, "menu: hidden when only openWith allowed and selection not archive")

    // Legacy extras true but list only modern: no legacy group.
    let modernOnlyWithFlag = parsePolicy(policyJSON(legacy: true, ids: default17IDs))
    let modernMenu = ShellMenuBuilder.build(selection: [archiveReport], policy: modernOnlyWithFlag)!
    expectEqual(topLevelIDs(modernMenu), default17IDs, "menu: legacyExtras alone does not add commands")
    expectEqual(modernMenu.filter { $0 == .separator }.count, 3, "menu: modernOnly separators")

    // Unrepresentable selections produce a single clear disabled message.
    let many = (0..<600).map { ShellSelectionItem(path: "/MyGoZipFixture/item-\($0)", isDirectory: false) }
    let manyMenu = ShellMenuBuilder.build(selection: many, policy: defaultPolicy())
    expectEqual(manyMenu, [.message(title: ShellUIMessages.selectionTooLarge(.en))], "menu: too many items produces clear message")
    let openWithOnly = parsePolicy(policyJSON(legacy: true, ids: ["archive.openWith"]))
    expect(ShellMenuBuilder.build(selection: many, policy: openWithOnly) == nil, "menu: no message when no allowed command applies to an oversized selection")
    let longPath = ShellSelectionItem(path: "/" + String(repeating: "a", count: 4096), isDirectory: false)
    expectEqual(ShellMenuBuilder.build(selection: [longPath], policy: defaultPolicy()), [.message(title: ShellUIMessages.selectionTooLarge(.en))], "menu: overlong path produces clear message")
    let duplicateSelection = [archiveReport, archiveReport]
    expectEqual(ShellMenuBuilder.build(selection: duplicateSelection, policy: defaultPolicy()), [.message(title: ShellUIMessages.selectionInvalid(.en))], "menu: duplicate selection produces clear message")
    let nonFile = ShellSelectionItem(path: "/MyGoZipFixture/a.7z", isDirectory: false, isFileURL: false)
    expectEqual(ShellMenuBuilder.build(selection: [nonFile], policy: defaultPolicy()), [.message(title: ShellUIMessages.selectionInvalid(.en))], "menu: non-file URL produces clear message")
    var bigPaths: [ShellSelectionItem] = []
    for index in 0..<5 {
        bigPaths.append(ShellSelectionItem(path: "/" + String(repeating: "a", count: 3998) + String(index), isDirectory: false))
    }
    expectEqual(ShellMenuBuilder.build(selection: bigPaths, policy: defaultPolicy()), [.message(title: ShellUIMessages.selectionTooLarge(.en))], "menu: total byte overflow produces clear message")
    let zhManyMenu = ShellMenuBuilder.build(selection: many, policy: zhPolicy())
    if case .message(let zhMessage)? = zhManyMenu?.first {
        expect(zhMessage.contains("MyGoZip："), "menu: zh-Hans selection message localized")
    } else {
        failedCount += 1
        failureNames.append("menu: zh-Hans selection message localized")
        print("FAIL: menu: zh-Hans selection message localized")
    }
}

// MARK: - Volume scope tests

func testVolumeScope() {
    let roots = LocalVolumeScope.mountRoots(from: [
        LocalVolumeCandidate(path: "/", isLocal: true),
        LocalVolumeCandidate(path: "/Volumes/USB", isLocal: true),
        LocalVolumeCandidate(path: "/Volumes/SMB", isLocal: false),
        LocalVolumeCandidate(path: "/Volumes/USB", isLocal: true),
        LocalVolumeCandidate(path: "/Volumes/Other/", isLocal: true),
    ])
    expectEqual(roots, ["/", "/Volumes/Other", "/Volumes/USB"], "volume: local roots deduped, sorted, root first, network excluded")
    expectEqual(LocalVolumeScope.mountRoots(from: []), ["/"], "volume: root always monitored")
    expectEqual(LocalVolumeScope.mountRoots(from: [LocalVolumeCandidate(path: "/Volumes/Net", isLocal: false)]), ["/"], "volume: only network volumes yields root")
}

// MARK: - Fixture vector emission for the Go codec cross-check

func emitVectorsIfRequested() {
    guard let directory = ProcessInfo.processInfo.environment["SHELL_FIXTURE_VECTORS_DIR"], !directory.isEmpty else {
        return
    }
    let fm = FileManager.default
    try? fm.createDirectory(atPath: directory, withIntermediateDirectories: true)
    var validTokens: [String] = []
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: [archiveReport.path], openType: nil)) {
        validTokens.append(token)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.openWith", paths: [archiveReport.path], openType: "7z")) {
        validTokens.append(token)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.openWith", paths: [archiveReport.path], openType: "")) {
        validTokens.append(token)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.create.7z", paths: [archiveReport.path, plainFile.path], openType: nil)) {
        validTokens.append(token)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/a\"b"], openType: nil)) {
        validTokens.append(token)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: ["/MyGoZipFixture/归档😀"], openType: nil)) {
        validTokens.append(token)
    }
    var boundaryPaths: [String] = []
    for index in 0..<512 {
        let suffix = String(index)
        boundaryPaths.append("/" + String(repeating: "0", count: 31 - suffix.count) + suffix)
    }
    if let token = try? ShellToken.encode(ShellTokenRequest(commandID: "archive.open", paths: boundaryPaths, openType: nil)) {
        validTokens.append(token)
    }
    for (index, token) in validTokens.enumerated() {
        try? Data(token.utf8).write(to: URL(fileURLWithPath: directory + "/valid-token-\(String(format: "%02d", index)).txt"))
    }
    var validPolicies: [String] = []
    validPolicies.append(policyJSON())
    validPolicies.append(policyJSON(language: "zh-Hans", legacy: true, ids: all20IDs))
    validPolicies.append(policyJSON(legacy: true, ids: legacy3IDs))
    validPolicies.append(policyJSON(ids: ["archive.hash.sha256"]))
    validPolicies.append(policyJSON() + " \n\t\r")
    validPolicies.append(policyJSON().replacingOccurrences(of: "\"language\":\"en\"", with: "\"language\":\"\\u0065n\""))
    let compact = policyJSON()
    let padded = "{" + String(repeating: " ", count: 4096 - compact.count) + compact.dropFirst()
    validPolicies.append(padded)
    for (index, text) in validPolicies.enumerated() {
        try? Data(text.utf8).write(to: URL(fileURLWithPath: directory + "/valid-policy-\(String(format: "%02d", index)).json"))
    }
    var invalidPolicies: [String] = []
    invalidPolicies.append("")
    invalidPolicies.append("not json")
    invalidPolicies.append("[]")
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "\"v\":1", with: "\"v\":1,\"v\":1"))
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "}", with: ",\"extra\":1}"))
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "\"language\":\"en\",", with: ""))
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "\"legacyExtras\":false", with: "\"legacyExtras\":null"))
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "\"language\":\"en\"", with: "\"language\":\"fr\""))
    invalidPolicies.append(policyJSON(legacy: false, ids: legacy3IDs))
    invalidPolicies.append(policyJSON(ids: []))
    invalidPolicies.append(policyJSON(ids: ["archive.open", "archive.open"]))
    invalidPolicies.append(policyJSON(ids: ["archive.open", "archive.notACommand"]))
    invalidPolicies.append(policyJSON(v: "2"))
    invalidPolicies.append(policyJSON(v: "\"1\""))
    invalidPolicies.append(policyJSON(v: "1.0"))
    invalidPolicies.append(policyJSON(legacy: true, ids: Array(default17IDs + legacy3IDs + ["archive.open"])))
    invalidPolicies.append(policyJSON().replacingOccurrences(of: "\"legacyExtras\":false", with: "\"legacyExtras\":\"false\""))
    invalidPolicies.append(policyJSON() + "x")
    invalidPolicies.append(policyJSON(manifest: "bad\\u0001version"))
    invalidPolicies.append("\u{FEFF}" + policyJSON())
    invalidPolicies.append("{" + String(repeating: " ", count: 4097 - compact.count) + compact.dropFirst())
    for (index, text) in invalidPolicies.enumerated() {
        try? Data(text.utf8).write(to: URL(fileURLWithPath: directory + "/invalid-policy-\(String(format: "%02d", index)).json"))
    }
    try? Data(fixtureManifest.utf8).write(to: URL(fileURLWithPath: directory + "/manifest-version.txt"))
}

// MARK: - Run

testPolicy()
testToken()
testMenu()
testVolumeScope()
emitVectorsIfRequested()

print("unit results: \(passedCount) passed, \(failedCount) failed")
if failedCount > 0 {
    print("failures:")
    for name in failureNames {
        print(" - \(name)")
    }
    exit(1)
}
exit(0)
