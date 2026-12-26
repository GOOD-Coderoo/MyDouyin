import UIKit
import XCTest
@testable import MyDouyin

/// The phone's side of #1583 to #1605, as Android has them.
@MainActor
final class PhoneParity1583To1605Tests: XCTestCase {
    private var window: UIWindow?

    override func tearDown() async throws {
        window?.isHidden = true
        window = nil
        MockURLProtocol.reset()
    }

    /// #1605: 翻译 puts a comment or a reply into Chinese in its place, and 查看原文 brings it back.
    func testCommentsTranslateInPlace() async throws {
        let harness = try DouyinHarness()
        let comments = #"{"items":[{"id":"c1","author":"a","text":"So good","translatable":true,"replyCount":1,"replies":[{"id":"r1","author":"b","text":"Agreed","translatable":true}]},{"id":"c2","author":"c","text":"好看"}],"total":2}"#
        for mode in ["tiktok", "youtube"] {
            MockURLProtocol.route("/api/v1/modes/\(mode)/comments", 200, Data(comments.utf8))
            MockURLProtocol.route("/api/v1/modes/\(mode)/comments/translate", 200, Data(#"{"text":"太棒了"}"#.utf8))
        }
        func card(_ source: ModeID) -> MediaCard { harness.repository.card(CoreMediaCard(source: source, id: "v1", title: "作品")) }

        let sheet = CommentsSheetController(card: card(.tiktok), store: harness.store)
        window = harness.show(sheet)
        await waitFor("the comments", in: window) { sheet.view.shows("Agreed") }
        XCTAssertEqual(sheet.view.shown(CommentTranslateButton.self).count, 2, "none on the Chinese one")
        try XCTUnwrap(sheet.view.button(titled: "翻译")).sendActions(for: .touchUpInside)
        await waitFor("the Chinese", in: window) { sheet.view.shows("太棒了") && !sheet.view.shows("So good") && sheet.view.shows("Agreed") }
        let asked = try XCTUnwrap(MockURLProtocol.captured(path: "/api/v1/modes/tiktok/comments/translate").last)
        XCTAssertEqual(try JSONDecoder().decode([String: String].self, from: asked.body), ["text": "So good"])
        try XCTUnwrap(sheet.view.button(titled: "查看原文")).sendActions(for: .touchUpInside)
        await waitFor("the original", in: window) { sheet.view.shows("So good") && !sheet.view.shows("太棒了") }

        let player = LongPlayerViewController(card: card(.youtube), episodeIndex: nil, multiLive: false, store: harness.store, router: harness.router, initialTab: 1)
        window = harness.show(player)
        func rows(_ view: UIView) -> [CommentRowView] { ((view as? CommentRowView).map { [$0] } ?? []) + view.subviews.flatMap(rows) }
        await waitFor("the player's comments", in: window) { rows(player.view).contains { $0.shows("So good") } }
        let row = try XCTUnwrap(rows(player.view).first { $0.shows("So good") })
        try XCTUnwrap(row.button(titled: "翻译")).sendActions(for: .touchUpInside)
        await waitFor("the Chinese in the player", in: window) { row.shows("太棒了") && row.button(titled: "查看原文") != nil }
    }
}
