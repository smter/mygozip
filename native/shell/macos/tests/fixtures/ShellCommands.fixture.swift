// TEST FIXTURE ONLY.
//
// This file mirrors the schema of native/shell/generated/ShellCommands.generated.swift
// (task-153). It exists so the Finder Sync core can be unit-tested before the
// generated table lands. The production build script never compiles this file;
// it requires the generated table and fails when it is missing. Do not copy
// fixture data into production sources.

enum ShellManifest {
    static let schemaVersion: Int = 1
    static let manifestVersion: String = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    static let tokenVersion: Int = 1
    static let maxTokenASCII: Int = 24000
    static let maxPayloadBytes: Int = 18000
    static let maxPaths: Int = 512
    static let maxPathBytes: Int = 4096
    static let maxTotalPathBytes: Int = 16384
    static let policyVersion: Int = 1
    static let maxPolicyBytes: Int = 4096
    static let legacyContextMenuClsid: String = "00000000-0000-0000-0000-000000000000"
    static let modernExplorerCommandClsid: String = "00000000-0000-0000-0000-000000000000"

    enum SelectionPredicate: String {
        case any
        case allArchives
        case singleArchive
        case singleRegularFile
    }

    enum LabelArgument: String {
        case none
        case archiveBase
        case selectionBase
    }

    enum ParamKind: String {
        case none
        case openType
    }

    struct Label {
        let en: String
        let zhHans: String
    }

    struct Group {
        let id: String
        let order: Int
        let separatorBefore: Bool
        let label: Label
    }

    struct Command {
        let id: String
        let group: String
        let order: Int
        let legacyOnly: Bool
        let params: ParamKind
        let selection: SelectionPredicate
        let labelArgument: LabelArgument
        let labelFallback: Label
        let runtimeGated: Bool
        let label: Label
    }

    struct OpenType {
        let value: String
        let format: String
        let verified: Bool
        let runtimeGated: Bool
        let label: Label
    }

    struct Surface {
        let id: String
        let legacyExtrasAllowed: Bool
    }

    struct AssociationDocument {
        let format: String
        let documentTypeName: String
        let extensions: [String]
        let uti: String?
        let role: String
        let handlerRank: String
        let catalogReadable: Bool
        let runtimeGated: Bool
    }

    static let groups: [Group] = [
        Group(id: "openTest", order: 1, separatorBefore: false, label: Label(en: "Open and test", zhHans: "打开与测试")),
        Group(id: "extract", order: 2, separatorBefore: true, label: Label(en: "Extract", zhHans: "解压")),
        Group(id: "addShare", order: 3, separatorBefore: true, label: Label(en: "Add and share", zhHans: "添加与分享")),
        Group(id: "verify", order: 4, separatorBefore: true, label: Label(en: "Verify", zhHans: "校验")),
        Group(id: "legacyExtras", order: 5, separatorBefore: true, label: Label(en: "Legacy extras", zhHans: "兼容旧版额外项")),
    ]

    static let commands: [Command] = [
        Command(id: "archive.open", group: "openTest", order: 1, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Open archive…", zhHans: "打开归档…")),
        Command(id: "archive.test", group: "openTest", order: 2, legacyOnly: false, params: .none, selection: .allArchives, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Test archive", zhHans: "测试归档")),
        Command(id: "archive.extract", group: "extract", order: 3, legacyOnly: false, params: .none, selection: .allArchives, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Extract files...", zhHans: "解压…")),
        Command(id: "archive.extract.here", group: "extract", order: 4, legacyOnly: false, params: .none, selection: .singleArchive, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Extract Here", zhHans: "解压到此处")),
        Command(id: "archive.extract.smart", group: "extract", order: 5, legacyOnly: false, params: .none, selection: .allArchives, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Extract Here (Smart)", zhHans: "智能解压")),
        Command(id: "archive.extract.to", group: "extract", order: 6, legacyOnly: false, params: .none, selection: .allArchives, labelArgument: .archiveBase, labelFallback: Label(en: "multiple archives", zhHans: "多个归档"), runtimeGated: true, label: Label(en: "Extract to “%s”", zhHans: "解压到“%s”文件夹")),
        Command(id: "archive.create", group: "addShare", order: 7, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Add to archive...", zhHans: "添加到归档…")),
        Command(id: "archive.create.7z", group: "addShare", order: 8, legacyOnly: false, params: .none, selection: .any, labelArgument: .selectionBase, labelFallback: Label(en: "Archive", zhHans: "归档"), runtimeGated: true, label: Label(en: "Add to “%s”.7z", zhHans: "添加到“%s”.7z")),
        Command(id: "archive.create.zip", group: "addShare", order: 9, legacyOnly: false, params: .none, selection: .any, labelArgument: .selectionBase, labelFallback: Label(en: "Archive", zhHans: "归档"), runtimeGated: true, label: Label(en: "Add to “%s”.zip", zhHans: "添加到“%s”.zip")),
        Command(id: "archive.create.andShare", group: "addShare", order: 10, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Compress and share...", zhHans: "压缩并分享…")),
        Command(id: "archive.create.7z.andShare", group: "addShare", order: 11, legacyOnly: false, params: .none, selection: .any, labelArgument: .selectionBase, labelFallback: Label(en: "Archive", zhHans: "归档"), runtimeGated: true, label: Label(en: "Compress to .7z and share", zhHans: "压缩为 .7z 并分享")),
        Command(id: "archive.create.zip.andShare", group: "addShare", order: 12, legacyOnly: false, params: .none, selection: .any, labelArgument: .selectionBase, labelFallback: Label(en: "Archive", zhHans: "归档"), runtimeGated: true, label: Label(en: "Compress to .zip and share", zhHans: "压缩为 .zip 并分享")),
        Command(id: "archive.hash.crc32", group: "verify", order: 13, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "CRC-32", zhHans: "CRC-32")),
        Command(id: "archive.hash.crc64", group: "verify", order: 14, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "CRC-64", zhHans: "CRC-64")),
        Command(id: "archive.hash.sha1", group: "verify", order: 15, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "SHA-1", zhHans: "SHA-1")),
        Command(id: "archive.hash.sha256", group: "verify", order: 16, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "SHA-256", zhHans: "SHA-256")),
        Command(id: "archive.hash.all", group: "verify", order: 17, legacyOnly: false, params: .none, selection: .any, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "All (*)", zhHans: "全部（*）")),
        Command(id: "archive.openWith", group: "legacyExtras", order: 18, legacyOnly: true, params: .openType, selection: .singleArchive, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Open with type", zhHans: "按类型打开")),
        Command(id: "archive.hash.sha256ToFile", group: "legacyExtras", order: 19, legacyOnly: true, params: .none, selection: .singleRegularFile, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "SHA-256 → file.sha256", zhHans: "SHA-256 → 文件.sha256")),
        Command(id: "archive.test.checksum", group: "legacyExtras", order: 20, legacyOnly: true, params: .none, selection: .singleRegularFile, labelArgument: .none, labelFallback: Label(en: "", zhHans: ""), runtimeGated: true, label: Label(en: "Checksum: Test", zhHans: "校验校验和")),
    ]

    static let openTypes: [OpenType] = [
        OpenType(value: "", format: "", verified: true, runtimeGated: true, label: Label(en: "Automatic", zhHans: "自动")),
        OpenType(value: "*", format: "", verified: false, runtimeGated: true, label: Label(en: "All (*)", zhHans: "全部（*）")),
        OpenType(value: "#", format: "", verified: false, runtimeGated: true, label: Label(en: "Compound (#)", zhHans: "复合（#）")),
        OpenType(value: "#:e", format: "", verified: false, runtimeGated: true, label: Label(en: "Compound (with extension) (#:e)", zhHans: "复合（含扩展名）(#:e)")),
        OpenType(value: "7z", format: "7z", verified: true, runtimeGated: true, label: Label(en: "7z", zhHans: "7z")),
        OpenType(value: "zip", format: "zip", verified: true, runtimeGated: true, label: Label(en: "zip", zhHans: "zip")),
        OpenType(value: "cab", format: "cab", verified: true, runtimeGated: true, label: Label(en: "cab", zhHans: "cab")),
        OpenType(value: "rar", format: "rar", verified: true, runtimeGated: true, label: Label(en: "rar", zhHans: "rar")),
    ]

    static let surfaces: [Surface] = [
        Surface(id: "win10.legacy", legacyExtrasAllowed: true),
        Surface(id: "win11.modern", legacyExtrasAllowed: true),
        Surface(id: "mac.finder", legacyExtrasAllowed: true),
    ]

    static let readableExtensions: [String] = [
        "7z", "zip", "gz", "gzip", "bz2", "bzip2", "xz", "tar", "wim", "rar", "zst", "br", "lz4", "lz5", "liz",
    ]

    static let documentTypes: [AssociationDocument] = [
        AssociationDocument(format: "7z", documentTypeName: "MyGoZip 7z Archive", extensions: ["7z"], uti: "org.7-zip.7-zip-archive", role: "Viewer", handlerRank: "Alternate", catalogReadable: true, runtimeGated: true),
    ]
}
