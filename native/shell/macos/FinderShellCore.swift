import Foundation

// MyGoZip Finder Sync core logic.
//
// This file contains only the presentation/forwarding logic allowed in the
// sandboxed Finder Sync extension: strict parsing of the non-sensitive shared
// policy, presentation rules from the generated shell table, selection
// predicate filtering, and construction of the versioned bridge token and
// mygozip:// URL. It never opens archives, reads passwords, touches the
// network, or writes shared state. The application re-validates every token
// with the same registry, plan, gates and confirmation path as any other
// entry point.

// MARK: - Wire constants shared with the Go app

enum ShellWire {
    static let surface = "mac.finder"
    static let policyKey = "policy"
    static let urlScheme = "mygozip"
    static let urlHost = "run"
    static let urlQueryName = "t"
}

// MARK: - Small validation helpers

/// Mirrors the identifier rules of the Go contract: non-empty, at most
/// maxBytes UTF-8 bytes, no NUL and no Unicode control characters.
func shellValidIdentifier(_ value: String, maxBytes: Int) -> Bool {
    if value.isEmpty || value.utf8.count > maxBytes { return false }
    for scalar in value.unicodeScalars {
        if scalar.value == 0 { return false }
        if scalar.properties.generalCategory == .control { return false }
    }
    return true
}

/// Native pre-emit path sanity. Full POSIX path grammar validation belongs to
/// the Go token codec; the extension only refuses values that can never be a
/// selected local absolute path and would be rejected anyway.
func shellIsAbsoluteTokenPath(_ path: String) -> Bool {
    guard path.hasPrefix("/") else { return false }
    for scalar in path.unicodeScalars {
        if scalar.value == 0 { return false }
        if scalar.properties.generalCategory == .control { return false }
    }
    return true
}

extension ShellManifest {
    static func shellCommand(withID id: String) -> Command? {
        commands.first { $0.id == id }
    }

    static func shellOpenType(withValue value: String) -> OpenType? {
        openTypes.first { $0.value == value }
    }

    static var shellReadableExtensionSet: Set<String> {
        Set(readableExtensions.map { $0.lowercased() })
    }
}

// MARK: - Shared policy (strict, fail closed)

struct ShellPolicy: Equatable {
    enum Language: String {
        case en
        case zhHans = "zh-Hans"
    }

    let manifestVersion: String
    let language: Language
    let legacyExtras: Bool
    let commandIDs: [String]
}

enum ShellPolicyError: Error, Equatable {
    case tooLarge
    case malformed
    case duplicateField
    case unknownField
    case missingField
    case invalidVersion
    case invalidManifestVersion
    case manifestMismatch
    case invalidLanguage
    case invalidLegacyExtras
    case invalidCommandIDs
    case unknownCommand
    case duplicateCommand
    case legacyNotEnabled
}

/// Strict JSON parser used only for the small policy document. It rejects
/// duplicate keys at every object level, nulls where a value is required,
/// trailing data and malformed numbers, mirroring the Go reference parser.
private enum StrictJSONValue {
    case object([(String, StrictJSONValue)])
    case array([StrictJSONValue])
    case string(String)
    case number(String)
    case bool(Bool)
    case null
}

private struct StrictJSONParser {
    private let bytes: [UInt8]
    private var index = 0
    private var depth = 0

    init(_ data: Data) {
        self.bytes = Array(data)
    }

    mutating func parseDocument() throws -> StrictJSONValue {
        skipWhitespace()
        let value = try parseValue()
        skipWhitespace()
        guard index == bytes.count else { throw ShellPolicyError.malformed }
        return value
    }

    private mutating func skipWhitespace() {
        while index < bytes.count {
            switch bytes[index] {
            case 0x20, 0x09, 0x0A, 0x0D:
                index += 1
            default:
                return
            }
        }
    }

    private func peek() -> UInt8? {
        index < bytes.count ? bytes[index] : nil
    }

    private mutating func parseValue() throws -> StrictJSONValue {
        guard let byte = peek() else { throw ShellPolicyError.malformed }
        switch byte {
        case 0x7B: // {
            return try parseObject()
        case 0x5B: // [
            return try parseArray()
        case 0x22: // "
            return .string(try parseString())
        case 0x74: // t
            try expectLiteral("true")
            return .bool(true)
        case 0x66: // f
            try expectLiteral("false")
            return .bool(false)
        case 0x6E: // n
            try expectLiteral("null")
            return .null
        case 0x2D, 0x30...0x39: // - or digit
            return .number(try parseNumber())
        default:
            throw ShellPolicyError.malformed
        }
    }

    private mutating func expectLiteral(_ literal: String) throws {
        let expected = Array(literal.utf8)
        guard index + expected.count <= bytes.count,
              Array(bytes[index..<(index + expected.count)]) == expected else {
            throw ShellPolicyError.malformed
        }
        index += expected.count
    }

    private mutating func parseObject() throws -> StrictJSONValue {
        depth += 1
        guard depth <= 32 else { throw ShellPolicyError.malformed }
        defer { depth -= 1 }
        index += 1 // {
        var pairs: [(String, StrictJSONValue)] = []
        var seen = Set<String>()
        skipWhitespace()
        if peek() == 0x7D { // }
            index += 1
            return .object(pairs)
        }
        while true {
            skipWhitespace()
            guard peek() == 0x22 else { throw ShellPolicyError.malformed }
            let key = try parseString()
            guard seen.insert(key).inserted else { throw ShellPolicyError.duplicateField }
            skipWhitespace()
            guard peek() == 0x3A else { throw ShellPolicyError.malformed } // :
            index += 1
            skipWhitespace()
            let value = try parseValue()
            pairs.append((key, value))
            skipWhitespace()
            switch peek() {
            case 0x2C: // ,
                index += 1
            case 0x7D: // }
                index += 1
                return .object(pairs)
            default:
                throw ShellPolicyError.malformed
            }
        }
    }

    private mutating func parseArray() throws -> StrictJSONValue {
        depth += 1
        guard depth <= 32 else { throw ShellPolicyError.malformed }
        defer { depth -= 1 }
        index += 1 // [
        var items: [StrictJSONValue] = []
        skipWhitespace()
        if peek() == 0x5D { // ]
            index += 1
            return .array(items)
        }
        while true {
            skipWhitespace()
            items.append(try parseValue())
            skipWhitespace()
            switch peek() {
            case 0x2C: // ,
                index += 1
            case 0x5D: // ]
                index += 1
                return .array(items)
            default:
                throw ShellPolicyError.malformed
            }
        }
    }

    private mutating func parseString() throws -> String {
        guard peek() == 0x22 else { throw ShellPolicyError.malformed }
        index += 1
        var out: [UInt8] = []
        while true {
            guard index < bytes.count else { throw ShellPolicyError.malformed }
            let byte = bytes[index]
            if byte == 0x22 {
                index += 1
                return String(decoding: out, as: UTF8.self)
            }
            if byte < 0x20 { throw ShellPolicyError.malformed }
            if byte == 0x5C { // backslash
                index += 1
                guard index < bytes.count else { throw ShellPolicyError.malformed }
                let escape = bytes[index]
                index += 1
                switch escape {
                case 0x22: out.append(0x22)
                case 0x5C: out.append(0x5C)
                case 0x2F: out.append(0x2F)
                case 0x62: out.append(0x08)
                case 0x66: out.append(0x0C)
                case 0x6E: out.append(0x0A)
                case 0x72: out.append(0x0D)
                case 0x74: out.append(0x09)
                case 0x75: // u
                    let first = try parseHex4()
                    if first >= 0xD800 && first <= 0xDBFF {
                        var scalarValue: UInt32 = 0xFFFD
                        if index + 1 < bytes.count, bytes[index] == 0x5C, bytes[index + 1] == 0x75 {
                            let saved = index
                            index += 2
                            let second = try parseHex4()
                            if second >= 0xDC00 && second <= 0xDFFF {
                                scalarValue = 0x10000 + ((first - 0xD800) << 10) + (second - 0xDC00)
                            } else {
                                index = saved
                            }
                        }
                        out.append(contentsOf: utf8Bytes(of: scalarValue))
                    } else if first >= 0xDC00 && first <= 0xDFFF {
                        out.append(contentsOf: utf8Bytes(of: 0xFFFD))
                    } else {
                        out.append(contentsOf: utf8Bytes(of: first))
                    }
                default:
                    throw ShellPolicyError.malformed
                }
            } else {
                out.append(byte)
                index += 1
            }
        }
    }

    private mutating func parseHex4() throws -> UInt32 {
        guard index + 4 <= bytes.count else { throw ShellPolicyError.malformed }
        var value: UInt32 = 0
        for _ in 0..<4 {
            let byte = bytes[index]
            index += 1
            value <<= 4
            switch byte {
            case 0x30...0x39: value += UInt32(byte - 0x30)
            case 0x41...0x46: value += UInt32(byte - 0x41 + 10)
            case 0x61...0x66: value += UInt32(byte - 0x61 + 10)
            default: throw ShellPolicyError.malformed
            }
        }
        return value
    }

    private func utf8Bytes(of value: UInt32) -> [UInt8] {
        guard let scalar = Unicode.Scalar(value) else {
            return Array("\u{FFFD}".utf8)
        }
        return Array(String(Character(scalar)).utf8)
    }

    private mutating func parseNumber() throws -> String {
        let start = index
        if peek() == 0x2D { index += 1 }
        guard let first = peek() else { throw ShellPolicyError.malformed }
        if first == 0x30 {
            index += 1
        } else if first >= 0x31 && first <= 0x39 {
            index += 1
            while let next = peek(), next >= 0x30 && next <= 0x39 { index += 1 }
        } else {
            throw ShellPolicyError.malformed
        }
        if peek() == 0x2E {
            index += 1
            guard let digit = peek(), digit >= 0x30 && digit <= 0x39 else {
                throw ShellPolicyError.malformed
            }
            while let next = peek(), next >= 0x30 && next <= 0x39 { index += 1 }
        }
        if let exponent = peek(), exponent == 0x65 || exponent == 0x45 {
            index += 1
            if let sign = peek(), sign == 0x2B || sign == 0x2D { index += 1 }
            guard let digit = peek(), digit >= 0x30 && digit <= 0x39 else {
                throw ShellPolicyError.malformed
            }
            while let next = peek(), next >= 0x30 && next <= 0x39 { index += 1 }
        }
        return String(decoding: bytes[start..<index], as: UTF8.self)
    }
}

enum ShellPolicyParser {
    /// Parse and fully validate one non-sensitive policy document. Any
    /// failure means the extension shows no menu; no defaults are guessed.
    static func parse(_ data: Data) throws -> ShellPolicy {
        guard data.count <= ShellManifest.maxPolicyBytes else { throw ShellPolicyError.tooLarge }
        guard String(data: data, encoding: .utf8) != nil else { throw ShellPolicyError.malformed }
        var parser = StrictJSONParser(data)
        let root = try parser.parseDocument()
        guard case .object(let pairs) = root else { throw ShellPolicyError.malformed }
        var fields: [String: StrictJSONValue] = [:]
        for (key, value) in pairs {
            guard fields[key] == nil else { throw ShellPolicyError.duplicateField }
            fields[key] = value
        }
        let required = ["v", "manifestVersion", "language", "legacyExtras", "commandIDs"]
        for key in fields.keys where !required.contains(key) {
            throw ShellPolicyError.unknownField
        }
        for key in required where fields[key] == nil {
            throw ShellPolicyError.missingField
        }
        guard case .number(let versionText)? = fields["v"],
              let version = Int(versionText),
              version == ShellManifest.policyVersion else {
            throw ShellPolicyError.invalidVersion
        }
        guard case .string(let manifestVersion)? = fields["manifestVersion"],
              shellValidIdentifier(manifestVersion, maxBytes: 256) else {
            throw ShellPolicyError.invalidManifestVersion
        }
        guard manifestVersion == ShellManifest.manifestVersion else {
            throw ShellPolicyError.manifestMismatch
        }
        guard case .string(let languageText)? = fields["language"],
              let language = ShellPolicy.Language(rawValue: languageText) else {
            throw ShellPolicyError.invalidLanguage
        }
        guard case .bool(let legacyExtras)? = fields["legacyExtras"] else {
            throw ShellPolicyError.invalidLegacyExtras
        }
        guard case .array(let commandValues)? = fields["commandIDs"],
              !commandValues.isEmpty,
              commandValues.count <= ShellManifest.commands.count else {
            throw ShellPolicyError.invalidCommandIDs
        }
        var seen = Set<String>()
        var commandIDs: [String] = []
        for value in commandValues {
            guard case .string(let id) = value else { throw ShellPolicyError.invalidCommandIDs }
            guard shellValidIdentifier(id, maxBytes: 64) else { throw ShellPolicyError.invalidCommandIDs }
            guard let command = ShellManifest.shellCommand(withID: id) else {
                throw ShellPolicyError.unknownCommand
            }
            guard seen.insert(id).inserted else { throw ShellPolicyError.duplicateCommand }
            if command.legacyOnly && !legacyExtras {
                throw ShellPolicyError.legacyNotEnabled
            }
            commandIDs.append(id)
        }
        return ShellPolicy(
            manifestVersion: manifestVersion,
            language: language,
            legacyExtras: legacyExtras,
            commandIDs: commandIDs
        )
    }
}

/// Reads the shared policy string written by the Go integration adapter. The
/// extension only reads; it never writes or removes shared values.
protocol ShellPolicySource {
    func loadPolicyData() -> Data?
}

struct UserDefaultsShellPolicySource: ShellPolicySource {
    private let defaults: UserDefaults?

    init(appGroupIdentifier: String) {
        self.defaults = UserDefaults(suiteName: appGroupIdentifier)
    }

    func loadPolicyData() -> Data? {
        guard let defaults = defaults,
              let object = defaults.object(forKey: ShellWire.policyKey),
              let text = object as? String else {
            return nil
        }
        return Data(text.utf8)
    }
}

// MARK: - Bridge token and URL

struct ShellTokenRequest: Equatable {
    let commandID: String
    let paths: [String]
    let openType: String?
}

enum ShellTokenError: Error, Equatable {
    case unknownCommand
    case invalidParams
    case invalidOpenType
    case unverifiedOpenType
    case noSelection
    case tooManyPaths
    case pathTooLong
    case pathsTooLarge
    case invalidPath
    case duplicatePath
    case payloadTooLarge
    case tokenTooLong
    case invalidURL
}

enum ShellToken {
    /// Build the exact compact UTF-8 JSON request and encode it as unpadded
    /// base64url. Only the size/count/byte limits are enforced here; the full
    /// schema and path grammar validation is done by the Go codec in the app.
    static func encode(_ request: ShellTokenRequest) throws -> String {
        guard let command = ShellManifest.shellCommand(withID: request.commandID) else {
            throw ShellTokenError.unknownCommand
        }
        var encodedOpenType: String?
        switch command.params {
        case .none:
            guard request.openType == nil else { throw ShellTokenError.invalidParams }
        case .openType:
            guard let value = request.openType else { throw ShellTokenError.invalidParams }
            guard let spec = ShellManifest.shellOpenType(withValue: value) else {
                throw ShellTokenError.invalidOpenType
            }
            guard spec.verified else { throw ShellTokenError.unverifiedOpenType }
            encodedOpenType = value
        }
        let paths = request.paths
        guard !paths.isEmpty else { throw ShellTokenError.noSelection }
        guard paths.count <= ShellManifest.maxPaths else { throw ShellTokenError.tooManyPaths }
        var total = 0
        var seen = Set<String>()
        for path in paths {
            let length = path.utf8.count
            guard length <= ShellManifest.maxPathBytes else { throw ShellTokenError.pathTooLong }
            guard shellIsAbsoluteTokenPath(path) else { throw ShellTokenError.invalidPath }
            guard seen.insert(path).inserted else { throw ShellTokenError.duplicatePath }
            total += length
            guard total <= ShellManifest.maxTotalPathBytes else { throw ShellTokenError.pathsTooLarge }
        }
        var json = "{\"v\":\(ShellManifest.tokenVersion),\"surface\":\(jsonString(ShellWire.surface)),\"command\":\(jsonString(command.id)),\"paths\":["
        json += paths.map(jsonString).joined(separator: ",")
        json += "]"
        if let openType = encodedOpenType {
            json += ",\"params\":{\"openType\":\(jsonString(openType))}"
        }
        json += "}"
        let payload = Data(json.utf8)
        guard payload.count <= ShellManifest.maxPayloadBytes else { throw ShellTokenError.payloadTooLarge }
        let token = base64url(payload)
        guard token.utf8.count <= ShellManifest.maxTokenASCII else { throw ShellTokenError.tokenTooLong }
        return token
    }

    /// Build the single URL value passed to NSWorkspace. The token is one
    /// query value and is never truncated, split, or interpolated into a
    /// command line.
    static func url(forToken token: String) throws -> URL {
        guard !token.isEmpty,
              token.utf8.count <= ShellManifest.maxTokenASCII,
              token.utf8.allSatisfy({ isBase64URLByte($0) }) else {
            throw ShellTokenError.invalidURL
        }
        guard let url = URL(string: "\(ShellWire.urlScheme)://\(ShellWire.urlHost)?\(ShellWire.urlQueryName)=\(token)") else {
            throw ShellTokenError.invalidURL
        }
        return url
    }

    static func jsonString(_ value: String) -> String {
        var out = "\""
        for scalar in value.unicodeScalars {
            switch scalar.value {
            case 0x22: out += "\\\""
            case 0x5C: out += "\\\\"
            case 0x08: out += "\\b"
            case 0x0C: out += "\\f"
            case 0x0A: out += "\\n"
            case 0x0D: out += "\\r"
            case 0x09: out += "\\t"
            case 0x00..<0x20:
                let hex = String(scalar.value, radix: 16, uppercase: false)
                out += "\\u" + String(repeating: "0", count: 4 - hex.count) + hex
            default:
                out.unicodeScalars.append(scalar)
            }
        }
        out += "\""
        return out
    }

    static func base64url(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    private static func isBase64URLByte(_ byte: UInt8) -> Bool {
        switch byte {
        case 0x41...0x5A, 0x61...0x7A, 0x30...0x39, 0x2D, 0x5F: return true
        default: return false
        }
    }
}

// MARK: - Menu building

struct ShellSelectionItem: Equatable {
    let path: String
    let isDirectory: Bool
    let isFileURL: Bool

    init(path: String, isDirectory: Bool, isFileURL: Bool = true) {
        self.path = path
        self.isDirectory = isDirectory
        self.isFileURL = isFileURL
    }
}

enum ShellMenuEntry: Equatable {
    case action(title: String, enabled: Bool, commandID: String, openType: String?)
    case submenu(title: String, enabled: Bool, children: [ShellMenuEntry])
    case separator
    case message(title: String)
}

enum ShellMenuProblem: Equatable {
    case tooLarge
    case invalid
}

enum ShellUIMessages {
    static func selectionTooLarge(_ language: ShellPolicy.Language) -> String {
        switch language {
        case .en:
            return "MyGoZip: the selection is too large to send (too many items or paths too long)."
        case .zhHans:
            return "MyGoZip：所选项目过多或路径过长，无法发送。"
        }
    }

    static func selectionInvalid(_ language: ShellPolicy.Language) -> String {
        switch language {
        case .en:
            return "MyGoZip: the selection cannot be sent to the app."
        case .zhHans:
            return "MyGoZip：无法将所选项目发送到应用。"
        }
    }

    static func sendFailed(_ language: ShellPolicy.Language) -> String {
        switch language {
        case .en:
            return "MyGoZip could not send this action. The selection may have changed or be too large."
        case .zhHans:
            return "MyGoZip 无法发送此操作：所选项目可能已变化或过大。"
        }
    }

    static func openFailed(_ language: ShellPolicy.Language) -> String {
        switch language {
        case .en:
            return "MyGoZip could not be opened. Make sure the app is installed."
        case .zhHans:
            return "无法打开 MyGoZip：请确认应用已安装。"
        }
    }
}

struct ShellSelectionFacts {
    let path: String
    let isDirectory: Bool
    let isFileURL: Bool
    let name: String
    let baseName: String?
    let parentName: String?
    let isArchive: Bool

    init(item: ShellSelectionItem, readableExtensions: Set<String>) {
        path = item.path
        isDirectory = item.isDirectory
        isFileURL = item.isFileURL
        name = (item.path as NSString).lastPathComponent
        let stripped = (name as NSString).deletingPathExtension
        baseName = stripped.isEmpty ? nil : stripped
        let parent = (item.path as NSString).deletingLastPathComponent
        if parent.isEmpty || parent == "/" {
            parentName = nil
        } else {
            let parentComponent = (parent as NSString).lastPathComponent
            parentName = parentComponent.isEmpty ? nil : parentComponent
        }
        let pathExtension = (name as NSString).pathExtension.lowercased()
        isArchive = item.isFileURL && !item.isDirectory && !pathExtension.isEmpty && readableExtensions.contains(pathExtension)
    }
}

enum ShellMenuBuilder {
    /// Build the menu model from the generated table and the validated policy.
    /// Returns nil when the policy is missing/invalid/mismatched, the selection
    /// is empty, or no allowed command applies. An unrepresentable selection
    /// returns a single disabled message instead of silently dropping items.
    static func build(selection: [ShellSelectionItem], policy: ShellPolicy?) -> [ShellMenuEntry]? {
        guard let policy = policy else { return nil }
        guard policy.manifestVersion == ShellManifest.manifestVersion else { return nil }
        guard !selection.isEmpty else { return nil }
        let readable = ShellManifest.shellReadableExtensionSet
        let facts = selection.map { ShellSelectionFacts(item: $0, readableExtensions: readable) }
        let selected = Set(policy.commandIDs)
        let groups = ShellManifest.groups.sorted { $0.order != $1.order ? $0.order < $1.order : $0.id < $1.id }
        // Decide applicability before reporting a transport-size problem: if
        // no allowed command would apply to this selection anyway, the
        // extension simply shows no menu.
        var hasApplicableCommand = false
        for group in groups {
            for command in ShellManifest.commands where command.group == group.id {
                guard selected.contains(command.id) else { continue }
                if command.legacyOnly && !policy.legacyExtras { continue }
                if matches(command.selection, facts: facts) {
                    hasApplicableCommand = true
                    break
                }
            }
            if hasApplicableCommand { break }
        }
        guard hasApplicableCommand else { return nil }
        if let problem = selectionProblem(selection) {
            let message = problem == .tooLarge
                ? ShellUIMessages.selectionTooLarge(policy.language)
                : ShellUIMessages.selectionInvalid(policy.language)
            return [.message(title: message)]
        }
        var entries: [ShellMenuEntry] = []
        var emittedGroup = false
        for group in groups {
            let commands = ShellManifest.commands
                .filter { $0.group == group.id }
                .sorted { $0.order != $1.order ? $0.order < $1.order : $0.id < $1.id }
            var groupEntries: [ShellMenuEntry] = []
            for command in commands {
                guard selected.contains(command.id) else { continue }
                if command.legacyOnly && !policy.legacyExtras { continue }
                guard matches(command.selection, facts: facts) else { continue }
                groupEntries.append(entry(for: command, facts: facts, language: policy.language))
            }
            guard !groupEntries.isEmpty else { continue }
            if emittedGroup && group.separatorBefore {
                entries.append(.separator)
            }
            entries.append(contentsOf: groupEntries)
            emittedGroup = true
        }
        return entries.isEmpty ? nil : entries
    }

    /// Validate only what is needed for the menu/token transport: file URLs,
    /// absolute paths, token count and byte limits, and simple duplicate
    /// handling. Full path grammar and archive semantics remain in the app.
    static func selectionProblem(_ selection: [ShellSelectionItem]) -> ShellMenuProblem? {
        if selection.count > ShellManifest.maxPaths { return .tooLarge }
        var total = 0
        var seen = Set<String>()
        for item in selection {
            guard item.isFileURL else { return .invalid }
            let length = item.path.utf8.count
            if length > ShellManifest.maxPathBytes { return .tooLarge }
            guard shellIsAbsoluteTokenPath(item.path) else { return .invalid }
            guard seen.insert(item.path).inserted else { return .invalid }
            total += length
            if total > ShellManifest.maxTotalPathBytes { return .tooLarge }
        }
        return nil
    }

    private static func matches(_ predicate: ShellManifest.SelectionPredicate, facts: [ShellSelectionFacts]) -> Bool {
        switch predicate {
        case .any:
            return !facts.isEmpty
        case .allArchives:
            return !facts.isEmpty && facts.allSatisfy { $0.isArchive }
        case .singleArchive:
            return facts.count == 1 && facts[0].isArchive
        case .singleRegularFile:
            return facts.count == 1 && facts[0].isFileURL && !facts[0].isDirectory
        }
    }

    private static func entry(for command: ShellManifest.Command, facts: [ShellSelectionFacts], language: ShellPolicy.Language) -> ShellMenuEntry {
        let title = title(for: command, facts: facts, language: language)
        if command.params == .openType {
            let children = ShellManifest.openTypes.map { openType -> ShellMenuEntry in
                .action(
                    title: localized(openType.label, language),
                    enabled: openType.verified,
                    commandID: command.id,
                    openType: openType.value
                )
            }
            let anyEnabled = children.contains { child in
                if case .action(_, let enabled, _, _) = child { return enabled }
                return false
            }
            return .submenu(title: title, enabled: anyEnabled, children: children)
        }
        return .action(title: title, enabled: true, commandID: command.id, openType: nil)
    }

    private static func title(for command: ShellManifest.Command, facts: [ShellSelectionFacts], language: ShellPolicy.Language) -> String {
        let template = localized(command.label, language)
        switch command.labelArgument {
        case .none:
            return template
        case .archiveBase:
            var argument: String?
            if facts.count == 1, facts[0].isArchive {
                argument = facts[0].baseName
            }
            let value = argument ?? localized(command.labelFallback, language)
            return template.replacingOccurrences(of: "%s", with: value)
        case .selectionBase:
            let value = selectionBase(facts) ?? localized(command.labelFallback, language)
            return template.replacingOccurrences(of: "%s", with: value)
        }
    }

    private static func selectionBase(_ facts: [ShellSelectionFacts]) -> String? {
        if facts.count == 1 {
            let fact = facts[0]
            if fact.isDirectory {
                return fact.name.isEmpty ? nil : fact.name
            }
            return fact.baseName
        }
        return facts.first?.parentName
    }

    private static func localized(_ label: ShellManifest.Label, _ language: ShellPolicy.Language) -> String {
        switch language {
        case .en: return label.en
        case .zhHans: return label.zhHans
        }
    }
}

// MARK: - Local volume scope

struct LocalVolumeCandidate: Equatable {
    let path: String
    let isLocal: Bool
}

/// The Finder Sync menu is only shown inside monitored directories. Finder
/// Sync does not cross filesystem boundaries, so every local mount root is
/// monitored. FileProvider-backed locations (iCloud Drive, synced Desktop and
/// Documents) may never receive Finder Sync menus; that platform limitation is
/// disclosed and not worked around here.
enum LocalVolumeScope {
    static func mountRoots(from candidates: [LocalVolumeCandidate]) -> [String] {
        var roots = Set<String>()
        for candidate in candidates where candidate.isLocal {
            let path = normalize(candidate.path)
            if !path.isEmpty {
                roots.insert(path)
            }
        }
        roots.insert("/")
        let others = roots.filter { $0 != "/" }.sorted()
        return ["/"] + others
    }

    private static func normalize(_ path: String) -> String {
        guard !path.isEmpty else { return "" }
        var normalized = path
        while normalized.count > 1 && normalized.hasSuffix("/") {
            normalized.removeLast()
        }
        return normalized
    }
}
