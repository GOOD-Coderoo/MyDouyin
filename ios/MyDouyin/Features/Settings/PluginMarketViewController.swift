import UIKit
import UniformTypeIdentifiers

/// 设置 → 插件市场: the core's market (GET /api/v1/plugins/market) with install, update, open and
/// uninstall. Every installed plugin opens on its own mode page.
@MainActor
final class PluginMarketViewController: UIViewController {

    private enum Content {
        case loading
        case failed(String)
        case loaded([Group])
    }

    /// A section of the list.
    private struct Group: Equatable {
        let title: String
        var entries: [PluginMarketEntry]
    }

    private let store: AppStore
    private let router: AppRouting
    private let tableView = UITableView(frame: .zero, style: .insetGrouped)
    private var content: Content = .loading

    init(store: AppStore, router: AppRouting) {
        self.store = store
        self.router = router
        super.init(nibName: nil, bundle: nil)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        title = "插件市场"
        navigationItem.largeTitleDisplayMode = .never
        view.backgroundColor = Theme.canvas

        tableView.backgroundColor = Theme.canvas
        tableView.dataSource = self
        tableView.delegate = self
        tableView.register(PluginMarketCell.self, forCellReuseIdentifier: PluginMarketCell.reuseId)
        tableView.register(UITableViewCell.self, forCellReuseIdentifier: "status")
        tableView.refreshControl = UIRefreshControl()
        tableView.refreshControl?.addTarget(self, action: #selector(handleRefresh), for: .valueChanged)
        tableView.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(tableView)
        NSLayoutConstraint.activate([
            tableView.topAnchor.constraint(equalTo: view.topAnchor),
            tableView.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            tableView.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            tableView.bottomAnchor.constraint(equalTo: view.bottomAnchor),
        ])
        showInstallFromFile()
        reload()
    }

    private func showInstallFromFile() {
        let item = UIBarButtonItem(title: "从文件安装", style: .plain, target: self, action: #selector(pickPackage))
        item.accessibilityLabel = "从本地文件安装（.zip）"
        navigationItem.rightBarButtonItem = item
    }

    /// `asCopy` hands over a copy in the app's own container, so no security-scoped access is to be held.
    @objc private func pickPackage() {
        let types = [UTType.zip, UTType(filenameExtension: "mdp")].compactMap { $0 }
        let picker = UIDocumentPickerViewController(forOpeningContentTypes: types, asCopy: true)
        picker.delegate = self
        present(picker, animated: true)
    }

    func install(packageAt file: URL) {
        let spinner = UIActivityIndicatorView(style: .medium)
        spinner.startAnimating()
        navigationItem.rightBarButtonItem = UIBarButtonItem(customView: spinner)
        Task { [weak self, store] in
            do {
                let plugin = try await store.installPlugin(at: file)
                ToastPresenter.show("已安装「\(plugin.label)」，可在模式切换面板打开", in: self)
                await self?.load(remote: false)
            } catch {
                let alert = UIAlertController(title: "安装失败", message: error.localizedDescription, preferredStyle: .alert)
                alert.addAction(UIAlertAction(title: "知道了", style: .cancel))
                self?.present(alert, animated: true)
            }
            self?.showInstallFromFile()
        }
    }

    private var groups: [Group] {
        if case .loaded(let groups) = content { return groups }
        return []
    }

    /// What is installed and the market as last read come up at once; the market's answer then takes their place (#2065).
    private func reload() {
        Task { [weak self] in
            await self?.load(remote: false)
            await self?.load(remote: true)
        }
    }

    private func load(remote: Bool) async {
        do {
            show(try await store.pluginMarket(remote: remote))
        } catch {
            if case .loaded = content {
                ToastPresenter.show("插件市场刷新失败：\(error.localizedDescription)", in: self)
            } else {
                content = .failed(error.localizedDescription)
                tableView.reloadData()
            }
        }
        if remote { tableView.refreshControl?.endRefreshing() }
    }

    private func show(_ entries: [PluginMarketEntry]) {
        let installing = Set(groups.flatMap(\.entries).filter { $0.state == .installing }.map(\.id))
        var fresh = [
            Group(title: "已安装", entries: entries.filter(\.isInstalled)),
            Group(title: "未安装", entries: entries.filter { !$0.isInstalled }),
        ].filter { !$0.entries.isEmpty }
        for group in fresh.indices {
            for row in fresh[group].entries.indices where installing.contains(fresh[group].entries[row].id) {
                fresh[group].entries[row].state = .installing
            }
        }
        if case .loaded(fresh) = content { return }
        content = .loaded(fresh)
        tableView.reloadData()
    }

    @objc private func handleRefresh() {
        Task { await load(remote: true) }
    }

    private func setState(_ state: PluginInstallState, for id: String) {
        var groups = groups
        for group in groups.indices {
            guard let row = groups[group].entries.firstIndex(where: { $0.id == id }) else { continue }
            groups[group].entries[row].state = state
            content = .loaded(groups)
            tableView.reloadRows(at: [IndexPath(row: row, section: group)], with: .none)
        }
    }

    private func install(_ entry: PluginMarketEntry) {
        let previous = entry.state
        setState(.installing, for: entry.id)
        Task { [weak self] in
            guard let self else { return }
            do {
                try await self.store.installPlugin(id: entry.id)
                let verb = if case .updateAvailable = previous { "已更新" } else { "已安装" }
                ToastPresenter.show("\(verb)「\(entry.label)」，可在模式切换面板打开", in: self)
                self.setState(.installed(version: entry.version), for: entry.id)
                await self.load(remote: false)
            } catch {
                self.setState(previous, for: entry.id)
                ToastPresenter.show("安装失败：\(error.localizedDescription)", in: self)
            }
        }
    }

    private func confirmUninstall(_ entry: PluginMarketEntry) {
        let alert = UIAlertController(
            title: "卸载「\(entry.label)」？",
            message: "它的模式会从切换面板消失。市场里的插件可以随时重装，本地插件要重新导入。",
            preferredStyle: .alert
        )
        alert.addAction(UIAlertAction(title: "取消", style: .cancel))
        alert.addAction(UIAlertAction(title: "卸载", style: .destructive) { [weak self] _ in
            self?.uninstall(entry)
        })
        present(alert, animated: true)
    }

    /// Leaves settings for the plugin's mode page on 发现.
    private func open(_ entry: PluginMarketEntry) {
        guard store.openPluginMode(entry.mode) else {
            ToastPresenter.show("「\(entry.label)」还在加载，请稍后再试", in: self)
            return
        }
        navigationController?.popToRootViewController(animated: false)
        router.switchToTab(.discover)
    }

    private func openSettings(_ entry: PluginMarketEntry) {
        let vc = PluginSettingsViewController(store: store, mode: entry.mode)
        navigationController?.pushViewController(vc, animated: true)
    }

    func uninstall(_ entry: PluginMarketEntry) {
        Task { [weak self] in
            guard let self else { return }
            do {
                try await self.store.uninstallPlugin(id: entry.id)
                ToastPresenter.show("已卸载「\(entry.label)」", in: self)
            } catch {
                ToastPresenter.show("卸载失败：\(error.localizedDescription)", in: self)
            }
            await self.load(remote: false)
        }
    }
}

extension PluginMarketViewController: UIDocumentPickerDelegate {
    func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt urls: [URL]) {
        if let file = urls.first { install(packageAt: file) }
    }
}

extension PluginMarketViewController: UITableViewDataSource, UITableViewDelegate {
    func numberOfSections(in tableView: UITableView) -> Int {
        if case .loaded(let groups) = content { return groups.count }
        return 1
    }

    func tableView(_ tableView: UITableView, numberOfRowsInSection section: Int) -> Int {
        if case .loaded(let groups) = content { return groups[section].entries.count }
        return 1
    }

    func tableView(_ tableView: UITableView, titleForHeaderInSection section: Int) -> String? {
        if case .loaded(let groups) = content { return groups[section].title }
        return nil
    }

    func tableView(_ tableView: UITableView, titleForFooterInSection section: Int) -> String? {
        guard section == tableView.numberOfSections - 1 else { return nil }
        return "插件在内核里运行，安装后出现在模式切换面板对应的分组里，点「打开」直达它的页面；点「⋯」、长按或左滑可卸载。声明 AI 找片的插件（如懂片帝）在搜索页可选「AI 找片」。\n\n右上角「从文件安装」用的是和电脑上一样的 .zip 包，只装你信任的来源；也可以在电脑上装好，再用客厅伴侣同步过来。"
    }

    func tableView(_ tableView: UITableView, cellForRowAt indexPath: IndexPath) -> UITableViewCell {
        switch content {
        case .loading, .failed:
            let cell = tableView.dequeueReusableCell(withIdentifier: "status", for: indexPath)
            var config = cell.defaultContentConfiguration()
            if case .failed(let message) = content {
                config.text = "插件市场加载失败"
                config.secondaryText = message
            } else {
                config.text = "正在加载插件市场…"
            }
            config.textProperties.color = Theme.textSecondary
            cell.contentConfiguration = config
            applyNativeSettingsCellChrome(cell, selectable: false)
            return cell
        case .loaded(let groups):
            let cell = tableView.dequeueReusableCell(withIdentifier: PluginMarketCell.reuseId, for: indexPath) as! PluginMarketCell
            let entry = groups[indexPath.section].entries[indexPath.row]
            cell.configure(entry, onAction: { [weak self] in
                guard let self else { return }
                switch entry.state {
                case .notInstalled, .updateAvailable: self.install(entry)
                case .installed: self.open(entry)
                case .installing: break
                }
            }, onSettings: entry.isInstalled && hasSettingsPage(entry) ? { [weak self] in
                self?.openSettings(entry)
            } : nil, menu: entry.isInstalled ? installedMenu(entry) : nil)
            return cell
        }
    }

    func entry(at indexPath: IndexPath) -> PluginMarketEntry? {
        groups.isEmpty ? nil : groups[indexPath.section].entries[indexPath.row]
    }

    /// 「⋯」 and a long press on an installed plugin (#2064). The core can remove any plugin the market lists, the
    /// preinstalled ones too; the sites built into the app are not in it.
    private func installedMenu(_ entry: PluginMarketEntry) -> UIMenu {
        var actions = [UIAction(title: "打开", image: UIImage(systemName: "arrow.up.forward.app")) { [weak self] _ in self?.open(entry) }]
        if hasSettingsPage(entry) {
            actions.append(UIAction(title: "插件设置", image: UIImage(systemName: "gearshape")) { [weak self] _ in self?.openSettings(entry) })
        }
        actions.append(UIAction(title: "卸载", image: UIImage(systemName: "trash"), attributes: .destructive) { [weak self] _ in
            self?.confirmUninstall(entry)
        })
        return UIMenu(children: actions)
    }

    func tableView(
        _ tableView: UITableView,
        contextMenuConfigurationForRowAt indexPath: IndexPath,
        point: CGPoint
    ) -> UIContextMenuConfiguration? {
        guard let entry = entry(at: indexPath), entry.isInstalled else { return nil }
        return UIContextMenuConfiguration(identifier: nil, previewProvider: nil) { [weak self] _ in self?.installedMenu(entry) }
    }

    private func hasSettingsPage(_ entry: PluginMarketEntry) -> Bool {
        entry.capabilities.contains(.settings) || entry.mode.hasTextSize
    }

    func tableView(_ tableView: UITableView, didSelectRowAt indexPath: IndexPath) {
        tableView.deselectRow(at: indexPath, animated: true)
        if let entry = entry(at: indexPath), entry.isInstalled { open(entry) }
    }

    func tableView(
        _ tableView: UITableView,
        trailingSwipeActionsConfigurationForRowAt indexPath: IndexPath
    ) -> UISwipeActionsConfiguration? {
        guard let entry = entry(at: indexPath) else { return nil }
        switch entry.state {
        case .installed, .updateAvailable:
            var actions: [UIContextualAction] = [
                UIContextualAction(style: .destructive, title: "卸载") { [weak self] _, _, done in
                    self?.confirmUninstall(entry)
                    done(true)
                },
            ]
            if hasSettingsPage(entry) {
                let settingsAction = UIContextualAction(style: .normal, title: "设置") { [weak self] _, _, done in
                    self?.openSettings(entry)
                    done(true)
                }
                settingsAction.backgroundColor = UIColor(coreHex: entry.accentHex) ?? Theme.accent(for: entry.mode)
                actions.append(settingsAction)
            }
            return UISwipeActionsConfiguration(actions: actions)
        case .notInstalled, .installing:
            return nil
        }
    }
}

@MainActor
final class PluginMarketCell: UITableViewCell {
    static let reuseId = "PluginMarketCell"

    private let iconView = UIImageView()
    private let titleLabel = UILabel()
    private let statusLabel = UILabel()
    private let summaryLabel = UILabel()
    private let metaLabel = UILabel()
    private let settingsButton = UIButton(type: .system)
    private let moreButton = UIButton(type: .system)
    private let buttonRow = UIStackView()
    private let actionButton = UIButton(type: .system)
    private let spinner = UIActivityIndicatorView(style: .medium)
    private var onAction: (() -> Void)?
    private var onSettings: (() -> Void)?

    override init(style: UITableViewCell.CellStyle, reuseIdentifier: String?) {
        super.init(style: style, reuseIdentifier: reuseIdentifier)
        applyNativeSettingsCellChrome(self, selectable: false)

        iconView.contentMode = .scaleAspectFit
        iconView.applyContinuousCorners(9)
        iconView.clipsToBounds = true

        titleLabel.font = Theme.Font.cardTitle()
        titleLabel.textColor = Theme.textPrimary
        statusLabel.font = Theme.Font.badge()
        summaryLabel.font = Theme.Font.caption()
        summaryLabel.textColor = Theme.textSecondary
        summaryLabel.numberOfLines = 2
        metaLabel.font = Theme.Font.meta()
        metaLabel.textColor = Theme.textTertiary
        metaLabel.numberOfLines = 2

        var settingsConfig = UIButton.Configuration.filled()
        settingsConfig.cornerStyle = .capsule
        settingsConfig.buttonSize = .small
        settingsConfig.image = UIImage(systemName: "gearshape.fill", withConfiguration: UIImage.SymbolConfiguration(pointSize: 12, weight: .semibold))
        settingsConfig.baseBackgroundColor = Theme.surfaceElevated
        settingsConfig.baseForegroundColor = Theme.textSecondary
        settingsButton.configuration = settingsConfig
        settingsButton.accessibilityLabel = "插件设置"
        settingsButton.addTarget(self, action: #selector(didTapSettings), for: .touchUpInside)
        settingsButton.setContentCompressionResistancePriority(.required, for: .horizontal)
        settingsButton.setContentHuggingPriority(.required, for: .horizontal)
        settingsButton.isHidden = true

        settingsConfig.image = UIImage(systemName: "ellipsis", withConfiguration: UIImage.SymbolConfiguration(pointSize: 12, weight: .semibold))
        moreButton.configuration = settingsConfig
        moreButton.accessibilityLabel = "更多操作"
        moreButton.showsMenuAsPrimaryAction = true
        moreButton.setContentCompressionResistancePriority(.required, for: .horizontal)

        var buttonConfig = UIButton.Configuration.filled()
        buttonConfig.cornerStyle = .capsule
        buttonConfig.buttonSize = .small
        buttonConfig.titleLineBreakMode = .byTruncatingTail
        actionButton.configuration = buttonConfig
        actionButton.addTarget(self, action: #selector(didTapAction), for: .touchUpInside)
        actionButton.setContentCompressionResistancePriority(.required, for: .horizontal)
        spinner.hidesWhenStopped = true

        let text = UIStackView(arrangedSubviews: [titleLabel, statusLabel, summaryLabel, metaLabel])
        text.axis = .vertical
        text.spacing = 3
        text.alignment = .leading
        buttonRow.addArrangedSubview(settingsButton)
        buttonRow.addArrangedSubview(moreButton)
        buttonRow.spacing = 6
        buttonRow.alignment = .center
        let trailing = UIStackView(arrangedSubviews: [actionButton, spinner, buttonRow])
        trailing.axis = .vertical
        trailing.spacing = 8
        let row = UIStackView(arrangedSubviews: [iconView, text, trailing])
        row.spacing = Theme.Space.md
        row.alignment = .center
        row.translatesAutoresizingMaskIntoConstraints = false
        contentView.addSubview(row)

        // ⚙ and ⋯ side by side; larger type widens it, and the text has the rest.
        let trailingWidth = trailing.widthAnchor.constraint(equalToConstant: 56)
        trailingWidth.priority = .required - 1
        NSLayoutConstraint.activate([
            trailingWidth,
            iconView.widthAnchor.constraint(equalToConstant: 40),
            iconView.heightAnchor.constraint(equalToConstant: 40),
            row.topAnchor.constraint(equalTo: contentView.topAnchor, constant: Theme.Space.md),
            row.bottomAnchor.constraint(equalTo: contentView.bottomAnchor, constant: -Theme.Space.md),
            row.leadingAnchor.constraint(equalTo: contentView.leadingAnchor, constant: Theme.Space.lg),
            row.trailingAnchor.constraint(equalTo: contentView.trailingAnchor, constant: -Theme.Space.lg),
        ])
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    func configure(_ entry: PluginMarketEntry, onAction: @escaping () -> Void, onSettings: (() -> Void)? = nil, menu: UIMenu? = nil) {
        self.onAction = onAction
        self.onSettings = onSettings
        let accent = UIColor(coreHex: entry.accentHex) ?? Theme.accent(for: entry.mode)
        ModeIcon.apply(entry, to: iconView)
        selectionStyle = entry.isInstalled ? .default : .none
        titleLabel.text = entry.official ? "\(entry.label) · 官方" : entry.label
        summaryLabel.text = entry.summary
        summaryLabel.isHidden = entry.summary.isEmpty

        metaLabel.text = Self.metaText(for: entry)
        settingsButton.isHidden = (onSettings == nil)
        moreButton.menu = menu
        buttonRow.isHidden = (menu == nil)
        if var sCfg = settingsButton.configuration {
            sCfg.baseForegroundColor = accent
            settingsButton.configuration = sCfg
        }

        let status: (String, UIColor)
        let actionTitle: String?
        switch entry.state {
        case .notInstalled:
            status = ("v\(entry.version)", Theme.textTertiary)
            actionTitle = "安装"
        case .installed(let version):
            status = ("已安装 v\(version)", Theme.textSecondary)
            actionTitle = "打开"
        case .updateAvailable(let installed, let latest):
            status = ("可更新 v\(installed) → v\(latest)", accent)
            actionTitle = "更新"
        case .installing:
            status = ("安装中…", accent)
            actionTitle = nil
        }
        statusLabel.text = status.0
        statusLabel.textColor = status.1

        if let actionTitle {
            spinner.stopAnimating()
            actionButton.isHidden = false
            var config = actionButton.configuration ?? .filled()
            config.title = actionTitle
            if case .installed = entry.state {
                config.baseBackgroundColor = Theme.surfaceElevated
                config.baseForegroundColor = accent
            } else {
                config.baseBackgroundColor = accent
                config.baseForegroundColor = .white
            }
            actionButton.configuration = config
        } else {
            actionButton.isHidden = true
            spinner.startAnimating()
        }
    }

    /// The author, then what the plugin does: the market's capability chips in display order.
    static func metaText(for entry: PluginMarketEntry) -> String {
        ([entry.author].filter { !$0.isEmpty } + PluginCapability.marketLabels(entry.capabilities)).joined(separator: " · ")
    }

    @objc private func didTapAction() {
        onAction?()
    }

    @objc private func didTapSettings() {
        onSettings?()
    }
}
