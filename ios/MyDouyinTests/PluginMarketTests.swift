import XCTest
@testable import MyDouyin

/// The plugin market and plugin AI search over the core's wire: fixtures written from
/// the Go types decode into the typed entries, and the client calls the new routes.
final class PluginMarketTests: XCTestCase {

    override func tearDown() {
        ModeRegistry.shared.reset()
        MockURLProtocol.reset()
        super.tearDown()
    }

    func testMarketFixtureDecodesIntoTypedStatesAndCapabilities() throws {
        let wire = try CoreJSON.decoder().decode(CorePluginMarketResponse.self, from: fixtureData("pluginMarketResponse"))
        let entries = wire.plugins.compactMap(PluginMarketEntry.init(wire:))
        XCTAssertEqual(entries.map(\.id), ["dongpian", "radio"])

        let dongpian = entries[0]
        XCTAssertEqual(dongpian.state, .updateAvailable(installed: "0.1.0", latest: "0.2.0"))
        XCTAssertEqual(dongpian.capabilities, [.search, .aiSearch])
        XCTAssertEqual(dongpian.mode, .dongpian)
        XCTAssertTrue(dongpian.official)

        XCTAssertEqual(entries[1].state, .notInstalled)
        XCTAssertEqual(entries[1].mode, ModeID(rawValue: "radio"), "radio opens on its own mode page, as every plugin does")

        var unknown = wire.plugins[1]
        unknown.state = "broken"
        XCTAssertNil(PluginMarketEntry(wire: unknown), "a state the app does not know is not shown")
    }

    func testMarketInstallAndUninstallCallTheCoreRoutes() async throws {
        let client = try makeClient()
        MockURLProtocol.respond(200, try fixtureData("pluginMarketResponse"))
        _ = try await client.pluginMarket()
        XCTAssertEqual(MockURLProtocol.last?.request.httpMethod, "GET")
        XCTAssertEqual(MockURLProtocol.last?.request.url?.path, "/api/v1/plugins/market")

        MockURLProtocol.respond(200, Data(#"{"ok":true}"#.utf8))
        try await client.installMarketPlugin(id: "dongpian")
        XCTAssertEqual(MockURLProtocol.last?.request.httpMethod, "POST")
        XCTAssertEqual(MockURLProtocol.last?.request.url?.path, "/api/v1/plugins/market/dongpian/install")

        try await client.removePlugin(id: "dongpian")
        XCTAssertEqual(MockURLProtocol.last?.request.httpMethod, "DELETE")
        XCTAssertEqual(MockURLProtocol.last?.request.url?.path, "/api/v1/plugins/dongpian")
    }

    @MainActor
    func testAPackageInstallsFromAFileAndSaysWhyNot() async throws {
        let harness = try DouyinHarness()
        MockURLProtocol.route("/api/v1/plugins", 200, try fixtureData("pluginInstallResult"))
        MockURLProtocol.route("/api/v1/plugins/market", 200, Data(#"{"plugins":[]}"#.utf8))
        let file = FileManager.default.temporaryDirectory.appendingPathComponent("mine.zip")
        try Data("PK-package".utf8).write(to: file)
        defer { try? FileManager.default.removeItem(at: file) }
        let market = PluginMarketViewController(store: harness.store, router: harness.router)
        let window = harness.show(market)
        defer { window.isHidden = true }

        await waitFor("the market", in: window) { MockURLProtocol.captured(path: "/api/v1/plugins/market").count == 2 }

        market.install(packageAt: file)
        await waitFor("the market again", in: window) { MockURLProtocol.captured(path: "/api/v1/plugins/market").count == 3 }
        let upload = try XCTUnwrap(MockURLProtocol.captured(path: "/api/v1/plugins").last)
        XCTAssertEqual(upload.request.httpMethod, "POST")
        XCTAssertEqual(upload.body, Data("PK-package".utf8))
        XCTAssertFalse(MockURLProtocol.captured(path: "/api/v1/modes").isEmpty, "its mode joins the deck")

        let reason = "插件「站点」需要插件接口 v99"
        MockURLProtocol.route("/api/v1/plugins", 400, Data(#"{"error":{"code":"bad_request","message":"\#(reason)"}}"#.utf8))
        market.install(packageAt: file)
        await waitFor("the reason", in: window) { (market.presentedViewController as? UIAlertController)?.message == reason }
    }

    /// #2065: the last market is there while the new one loads, installed plugins first. #2064: 「⋯」 uninstalls.
    @MainActor
    func testTheLastMarketShowsAtOnceAndAnInstalledPluginUninstalls() async throws {
        func market(_ radio: String, _ ids: String...) -> Data {
            let plugins = ids.map { #"{"id":"\#($0)","label":"\#($0)","version":"1.0.0","state":"not_installed"}"# }
                + [#"{"id":"radio","label":"网络电台","description":"听全国各地的电台","version":"1.0.0","installedVersion":"1.0.0","state":"\#(radio)","capabilities":["settings"]}"#]
            return Data("{\"plugins\":[\(plugins.joined(separator: ","))]}".utf8)
        }
        let harness = try DouyinHarness()
        let path = "/api/v1/plugins/market"
        MockURLProtocol.route(path + "?remote=false", 200, market("installed", "old"))
        MockURLProtocol.route(path, 200, market("installed", "old", "new"))
        MockURLProtocol.delay(path, 1.5)
        let page = PluginMarketViewController(store: harness.store, router: harness.router)
        let window = harness.show(page)
        defer { window.isHidden = true }
        let table = try XCTUnwrap(page.view.shown(UITableView.self).first)
        func rows() -> [Int] { (0..<table.numberOfSections).map(table.numberOfRows(inSection:)) }

        await waitFor("the last market", in: window) { rows() == [1, 1] }
        XCTAssertEqual(page.tableView(table, titleForHeaderInSection: 0), "已安装")
        await waitFor("the new one", in: window) { rows() == [1, 2] }
        await saveScreen(window, "2064-market")

        XCTAssertNil(page.tableView(table, contextMenuConfigurationForRowAt: IndexPath(row: 0, section: 1), point: .zero))
        XCTAssertNotNil(page.tableView(table, contextMenuConfigurationForRowAt: IndexPath(row: 0, section: 0), point: .zero))
        let more = try XCTUnwrap(page.view.shown(UIButton.self).first { $0.accessibilityLabel == "更多操作" })
        let uninstall = try XCTUnwrap(more.menu?.children.last as? UIAction)
        XCTAssertEqual(uninstall.title, "卸载")
        more.sendAction(uninstall)
        await waitFor("the question", in: window) { page.presentedViewController is UIAlertController }
        page.dismiss(animated: false)

        MockURLProtocol.route("/api/v1/plugins/radio", 200, Data(#"{"ok":true}"#.utf8))
        MockURLProtocol.route(path + "?remote=false", 200, market("not_installed", "old", "new"))
        page.uninstall(try XCTUnwrap(page.entry(at: IndexPath(row: 0, section: 0))))
        await waitFor("it gone from 已安装", in: window) { rows() == [3] }
        XCTAssertEqual(MockURLProtocol.captured(path: "/api/v1/plugins/radio").last?.request.httpMethod, "DELETE")
        XCTAssertFalse(MockURLProtocol.captured(path: "/api/v1/modes").isEmpty, "its mode leaves the deck")
    }

    func testSyncNamesThePluginsLeftOut() throws {
        let synced = try CoreJSON.decoder().decode(CoreCompanionSyncResult.self, from: fixtureData("companionSyncResult"))
        XCTAssertEqual(synced.skippedPlugins, [])
        let skipped = try CoreJSON.decoder().decode(CoreCompanionSyncResult.self, from: fixtureData("companionSyncSkipped"))
        XCTAssertEqual(skipped.skippedPlugins, ["mine（脚本有错）"])
    }

    func testAISearchPostsPromptAndDecodesAnswerAndCards() async throws {
        let client = try makeClient()
        MockURLProtocol.respond(200, try fixtureData("aiSearchResponse"))
        let response = try await client.aiSearch(mode: "dongpian", prompt: "主角穿越回古代当医生")
        XCTAssertEqual(response.answer, "推荐《三体》")
        XCTAssertEqual(response.items.map(\.id), ["BV1xx411c7mD"])

        let captured = try XCTUnwrap(MockURLProtocol.last)
        XCTAssertEqual(captured.request.httpMethod, "POST")
        XCTAssertEqual(captured.request.url?.path, "/api/v1/modes/dongpian/ai_search")
        let body = try XCTUnwrap(JSONSerialization.jsonObject(with: captured.body) as? [String: Any])
        XCTAssertEqual(body["prompt"] as? String, "主角穿越回古代当医生")
    }

    private func makeClient() throws -> CoreClient {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [MockURLProtocol.self]
        return try CoreClient(
            endpoint: CoreEndpoint(apiBaseUrl: "http://127.0.0.1:43210", token: "test-token"),
            configuration: configuration
        )
    }

    private func fixtureData(_ key: String) throws -> Data {
        let url = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "contract_fixtures", withExtension: "json"))
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        return try JSONSerialization.data(withJSONObject: try XCTUnwrap(root[key], "fixture \(key)"))
    }
}
