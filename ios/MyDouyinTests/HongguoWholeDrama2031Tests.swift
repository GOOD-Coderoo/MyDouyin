import UIKit
import XCTest
@testable import MyDouyin

/// #2031: 看完整 in 刷剧 opens the drama's own page, and back from it the feed is where it was.
@MainActor
final class HongguoWholeDrama2031Tests: XCTestCase {
    private var window: UIWindow?
    private var clip: URL?

    override func tearDown() async throws {
        if let clip { try? FileManager.default.removeItem(at: clip) }
        window?.isHidden = true
        window = nil
        MockURLProtocol.reset()
    }

    func test看完整OpensTheDramaAndBackFindsTheFeedAsLeft() async throws {
        let harness = try DouyinHarness()
        MockURLProtocol.route("/api/v1/settings", 200, Data("{}".utf8))
        let episodes = (0..<60).map { #"{"index":\#($0),"id":"b-e\#($0)","title":"第\#($0 + 1)集"}"# }.joined(separator: ",")
        MockURLProtocol.route("/api/v1/modes/hongguo/detail", 200, Data(#"{"card":{"source":"hongguo","id":"b","title":"短剧b","totalEpisodes":60},"description":"简介","routes":[{"id":"route-0","name":"选集","episodes":[\#(episodes)]}],"resumeRouteId":"route-0","resumeEpisodeIndex":4,"resumePositionSec":30}"#.utf8))
        let file = try await DouyinHarness.clip()
        clip = file
        let feed = harness.dramaFeed(["a", "b", "c"], clip: file, embedded: true)
        let nav = UINavigationController(rootViewController: feed)
        nav.setNavigationBarHidden(true, animated: false)
        window = harness.show(nav)
        window.map(putOnScreen)
        await waitFor("the feed", in: window) { feed.isPlayingOnScreen }
        feed.scrollToPage(1, animated: false)
        await waitFor("the second drama", in: window) { feed.isPlayingOnScreen && feed.currentPageCard?.id == "b" }

        func button() -> UIButton? {
            let middle = CGPoint(x: feed.view.bounds.midX, y: feed.view.bounds.midY)
            return feed.view.shown(UICollectionViewCell.self).first { $0.convert($0.bounds, to: feed.view).contains(middle) }?
                .shown(UIButton.self).first { $0.accessibilityIdentifier == "shortFeed.wholeDrama" }
        }
        harness.store.settings.hidesShortCaption = true
        feed.view.layoutIfNeeded()
        XCTAssertNotNil(button(), "隐藏作者与标题 leaves it")
        harness.store.settings.hidesShortCaption = false
        await saveScreen(window, "2031-feed")

        // A touch on it reaches it.
        let key = try XCTUnwrap(button())
        let hit = feed.view.hitTest(key.convert(CGPoint(x: key.bounds.midX, y: key.bounds.midY), to: feed.view), with: nil)
        XCTAssertTrue(hit === key, "\(String(describing: hit))")
        key.sendActions(for: .touchUpInside)
        await waitFor("the drama's page", in: window) { nav.topViewController is MediaDetailViewController && nav.transitionCoordinator == nil }
        let page = try XCTUnwrap(nav.topViewController)
        await waitFor("its episodes, and going on where it was left", in: window) { page.view.shows("第 5 集") || page.view.shows("续播") }
        XCTAssertFalse(feed.isPlayingOnScreen, "nothing plays under it")
        await saveScreen(window, "2031-detail")

        nav.popViewController(animated: false)
        await waitFor("the same drama playing on", in: window) { feed.isPlayingOnScreen }
        XCTAssertEqual(feed.currentPageIndex, 1)
        XCTAssertEqual(feed.currentPageCard?.id, "b")

        // #2063: 横屏 goes on in the full-screen player, turned.
        let turn = try XCTUnwrap(feed.view.shown(UIButton.self).first { $0.accessibilityIdentifier == "shortFeed.turn" })
        XCTAssertEqual(turn.title(for: .normal), "横屏")
        await saveScreen(window, "2063-ios-feed")
        turn.sendActions(for: .touchUpInside)
        await waitFor("the player, turned", in: window) {
            feed.presentedViewController is ShortFeedViewController && self.window?.windowScene?.interfaceOrientation.isLandscape == true
        }
        let player = try XCTUnwrap(feed.presentedViewController as? ShortFeedViewController)
        await waitFor("the drama in it", in: window) { player.isPlayingOnScreen }
        XCTAssertEqual(player.currentPageCard?.id, "b")
        XCTAssertTrue(player.view.shown(UIButton.self).contains { $0.accessibilityIdentifier == "shortFeed.turn" && $0.title(for: .normal) == "竖屏" })
        XCTAssertTrue(player.view.shown(UIButton.self).contains { $0.accessibilityIdentifier == "shortFeed.dramaDanmakuToggle" })
        await saveScreen(window, "2063-ios-landscape")
        player.turnWindow(to: .portrait) {}
        player.dismiss(animated: false)
        await waitFor("the feed again", in: window) { feed.isPlayingOnScreen }
        feed.scrollToPage(2, animated: false)
        XCTAssertEqual(feed.currentPageCard?.id, "c", "a swipe still goes to the next drama")
    }

    /// #2104: 横屏 is in the middle right under a landscape picture, in 刷剧 and the drama alone, where a touch reaches
    /// it; an upright picture leaves it over the title.
    func testTurningIsUnderThePicture() async throws {
        for (name, size, embedded) in [("feed", CGSize(width: 160, height: 90), true), ("drama", CGSize(width: 160, height: 90), false), ("upright", CGSize(width: 90, height: 160), true)] {
            let harness = try DouyinHarness()
            MockURLProtocol.route("/api/v1/settings", 200, Data("{}".utf8))
            let file = try await DouyinHarness.clip(width: Int(size.width), height: Int(size.height))
            clip = file
            let feed = harness.dramaFeed(["a"], clip: file, embedded: embedded)
            window = harness.show(feed)
            window.map(putOnScreen)
            func video() -> PlayerVideoView? { feed.view.shown(PlayerVideoView.self).first { !$0.videoRect.isEmpty } }
            func key() -> UIButton? { feed.view.shown(UIButton.self).first { $0.accessibilityIdentifier == "shortFeed.turn" } }
            await waitFor("the picture", in: window) { feed.isPlayingOnScreen && video() != nil && key() != nil }
            try? await Task.sleepCompat(seconds: 1)
            feed.view.layoutIfNeeded()
            let turn = try XCTUnwrap(key()), shown = try XCTUnwrap(video())
            let at = feed.view.convert(turn.bounds, from: turn)
            let picture = feed.view.convert(shown.videoRect, from: shown)
            let detail = try XCTUnwrap(feed.view.shown(UIButton.self).first { $0.accessibilityIdentifier == "shortFeed.wholeDrama" })
            XCTAssertLessThan(at.maxY, feed.view.convert(detail.bounds, from: detail).minY, name)
            if name == "upright" {
                XCTAssertEqual(at.minX, 14, accuracy: 1, name)
            } else {
                XCTAssertEqual(at.minY, picture.maxY + 12, accuracy: 1, name)
                XCTAssertEqual(at.midX, feed.view.bounds.midX, accuracy: 1, name)
            }
            XCTAssertTrue(feed.view.hitTest(CGPoint(x: at.midX, y: at.midY), with: nil) === turn, name)
            await saveScreen(window, "2104-ios-\(name)")
            window?.isHidden = true
        }
    }

    func testOnlyTheFeedHasIt() async throws {
        let harness = try DouyinHarness()
        let feed = ShortFeedViewController(items: [harness.card("1")], embedded: true, store: harness.store, router: harness.router)
        window = harness.show(feed)
        window?.layoutIfNeeded()
        XCTAssertFalse(feed.view.shown(UIButton.self).contains { $0.accessibilityIdentifier == "shortFeed.wholeDrama" })
    }
}
