import AppKit
import FinderSync

/// Thin Finder Sync principal class. All menu presentation rules live in
/// FinderShellCore; this class only observes local mount roots, reads the
/// shared policy, builds the NSMenu, and forwards one bridge URL to the app.
final class FinderSyncExtension: FIFinderSync {
    private let policySource: ShellPolicySource

    override init() {
        self.policySource = UserDefaultsShellPolicySource(appGroupIdentifier: ShellAppGroup.identifier)
        super.init()
        updateDirectoryURLs()
        let center = NSWorkspace.shared.notificationCenter
        center.addObserver(
            self,
            selector: #selector(volumesChanged(_:)),
            name: NSWorkspace.didMountNotification,
            object: nil
        )
        center.addObserver(
            self,
            selector: #selector(volumesChanged(_:)),
            name: NSWorkspace.didUnmountNotification,
            object: nil
        )
    }

    deinit {
        NSWorkspace.shared.notificationCenter.removeObserver(self)
    }

    @objc private func volumesChanged(_ notification: Notification) {
        updateDirectoryURLs()
    }

    /// Monitor the root filesystem and every other user-visible local mount
    /// root. Finder Sync does not cross filesystem boundaries, so each volume
    /// root must be listed; network volumes are excluded, and FileProvider
    /// locations (iCloud Drive and synced Desktop/Documents) may never show a
    /// Finder Sync menu at all.
    private func updateDirectoryURLs() {
        let mounted = FileManager.default.mountedVolumeURLs(
            includingResourceValuesForKeys: [.volumeIsLocalKey],
            options: [.skipHiddenVolumes]
        ) ?? []
        var candidates: [LocalVolumeCandidate] = mounted.map { url in
            let values = try? url.resourceValues(forKeys: [.volumeIsLocalKey])
            return LocalVolumeCandidate(path: url.path, isLocal: values?.volumeIsLocal ?? false)
        }
        // The root filesystem is always local and is always monitored.
        candidates.append(LocalVolumeCandidate(path: "/", isLocal: true))
        let roots = LocalVolumeScope.mountRoots(from: candidates).map { URL(fileURLWithPath: $0) }
        FIFinderSyncController.default().directoryURLs = Set(roots)
    }

    override func menu(for menuKind: FIMenuKind) -> NSMenu? {
        guard menuKind == .contextualMenuForItems else { return nil }
        guard let data = policySource.loadPolicyData(),
              let policy = try? ShellPolicyParser.parse(data) else {
            // Missing, corrupt, oversized or version-mismatched policy: no menu.
            return nil
        }
        guard let urls = FIFinderSyncController.default().selectedItemURLs(), !urls.isEmpty else {
            return nil
        }
        let selection = urls.map { url -> ShellSelectionItem in
            let isDirectory = (try? url.resourceValues(forKeys: [.isDirectoryKey]).isDirectory) ?? url.hasDirectoryPath
            return ShellSelectionItem(path: url.path, isDirectory: isDirectory, isFileURL: url.isFileURL)
        }
        guard let entries = ShellMenuBuilder.build(selection: selection, policy: policy) else {
            return nil
        }
        return makeMenu(entries)
    }

    private func makeMenu(_ entries: [ShellMenuEntry]) -> NSMenu {
        let menu = NSMenu(title: "MyGoZip")
        menu.autoenablesItems = false
        append(entries, to: menu)
        return menu
    }

    private func append(_ entries: [ShellMenuEntry], to menu: NSMenu) {
        for entry in entries {
            switch entry {
            case .separator:
                menu.addItem(.separator())
            case .message(let title):
                let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
                item.isEnabled = false
                menu.addItem(item)
            case .action(let title, let enabled, let commandID, let openType):
                let item = NSMenuItem(
                    title: title,
                    action: enabled ? #selector(performShellAction(_:)) : nil,
                    keyEquivalent: ""
                )
                item.target = enabled ? self : nil
                item.isEnabled = enabled
                if enabled {
                    item.representedObject = ShellMenuActionBox(commandID: commandID, openType: openType)
                }
                menu.addItem(item)
            case .submenu(let title, let enabled, let children):
                let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
                let submenu = NSMenu(title: title)
                submenu.autoenablesItems = false
                append(children, to: submenu)
                item.submenu = submenu
                item.isEnabled = enabled
                menu.addItem(item)
            }
        }
    }

    @objc private func performShellAction(_ sender: NSMenuItem) {
        guard let box = sender.representedObject as? ShellMenuActionBox else { return }
        let language = currentLanguage()
        guard let urls = FIFinderSyncController.default().selectedItemURLs(), !urls.isEmpty else {
            return
        }
        guard urls.allSatisfy({ $0.isFileURL }) else {
            showMessage(ShellUIMessages.selectionInvalid(language))
            return
        }
        let request = ShellTokenRequest(
            commandID: box.commandID,
            paths: urls.map { $0.path },
            openType: box.openType
        )
        do {
            let token = try ShellToken.encode(request)
            let url = try ShellToken.url(forToken: token)
            if !NSWorkspace.shared.open(url) {
                showMessage(ShellUIMessages.openFailed(language))
            }
        } catch {
            showMessage(ShellUIMessages.sendFailed(language))
        }
    }

    private func currentLanguage() -> ShellPolicy.Language {
        guard let data = policySource.loadPolicyData(),
              let policy = try? ShellPolicyParser.parse(data) else {
            return .en
        }
        return policy.language
    }

    private func showMessage(_ text: String) {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "MyGoZip"
        alert.informativeText = text
        alert.addButton(withTitle: "OK")
        alert.runModal()
    }
}

/// Carries one menu action without exposing the token or any path in the
/// menu item representation.
final class ShellMenuActionBox: NSObject {
    let commandID: String
    let openType: String?

    init(commandID: String, openType: String?) {
        self.commandID = commandID
        self.openType = openType
    }
}
