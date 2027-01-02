package dev.margbug.mydouyin.tv.ui

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onLast
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipe
import dev.margbug.mydouyin.tv.core.AuthModeStatus
import dev.margbug.mydouyin.tv.core.AuthStatus
import dev.margbug.mydouyin.tv.core.Mode
import dev.margbug.mydouyin.tv.remote.RemoteState
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/** #1986: the counts of 我的 open what is behind them, and 观看历史 stands beside 收藏. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "zh-w390dp-h844dp-port-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MyPeople1986Test {
    @get:Rule val compose = createAndroidComposeRule<ComponentActivity>()
    private val core = PhoneTestCore(compose)

    @After fun stop() = core.stop()

    private fun person(id: String, name: String, extra: String = "", badge: String = "") =
        """{"source":"douyin","id":"user:$id","title":"$name","author":"$name","authorId":"$id","subtitle":"3.2万粉丝 · 86作品","badge":"$badge","extra":{"kind":"user"$extra}}"""

    private fun open(): AppViewModel {
        core.route = { req, _ ->
            val url = req.requestUrl!!
            when (url.encodedPath) {
                "/api/v1/modes/douyin/channels" -> PhoneTestCore.json("""{"channels":[{"id":"picks","title":"精选","kind":"grid"}]}""")
                "/api/v1/modes/douyin/me" -> PhoneTestCore.json("""{"id":"MS4","name":"阿岚","handle":"alan_sea","followers":7,"following":95,"likes":985000}""")
                "/api/v1/modes/douyin/feed" -> PhoneTestCore.json(
                    when (val channel = url.queryParameter("channel")) {
                        "me:following" -> """{"items":[${person("sec-c", "夜航的船长", ""","liveId":"live:77"""", "直播中")},${person("sec-a", "山野食堂")},${person("sec-b", "老陈修相机")}]}"""
                        "me:followers" -> """{"items":[${person("sec-f", "小满")}]}"""
                        else -> """{"items":[${(1..4).joinToString { """{"source":"douyin","id":"$channel-$it","title":"$channel 第 $it 条","aspect":"9:16","extra":{"likes":${it * 1370}}}""" }}]}"""
                    },
                )
                else -> null
            }
        }
        core.start()
        val vm = core.readyVm(Mode.DOUYIN)
        compose.setContent { CompositionLocalProvider(LocalIsTv provides false) { AppRoot(vm) } }
        core.await { vm.channels is Load.Ready }
        core.setState(vm, "auth", AuthStatus(mapOf("douyin" to AuthModeStatus(signedIn = true))))
        compose.onAllNodesWithText("我的").onLast().performClick()
        core.await { vm.myPage.profiles[Mode.DOUYIN] is Load.Ready }
        compose.waitForIdle()
        return vm
    }

    private fun tap(text: String) {
        compose.onNode(hasText(text, substring = true) and hasClickAction()).performClick()
        compose.waitForIdle()
    }

    private fun played() = core.requests.filter { it.first.requestUrl!!.encodedPath == "/api/v1/play" }.map { it.second }

    @Test fun followingOpensTheRoomOfSomeoneOnAir() {
        val vm = open()
        tap("关注")
        core.await { vm.feeds["douyin/me:following"]?.load is Load.Ready }
        compose.onNodeWithText("直播中").assertIsDisplayed()
        compose.onNodeWithText("主页").assertDoesNotExist()
        compose.saveUiCapture("1986-following")
        tap("夜航的船长")
        core.await { played().isNotEmpty() }
        assertTrue(played().first(), "live:77" in played().first())
    }

    @Test fun someoneOffAirOpensTheirPage() {
        val vm = open()
        tap("关注")
        core.await { vm.feeds["douyin/me:following"]?.load is Load.Ready }
        tap("山野食堂")
        assertEquals("sec-a", vm.creator?.authorId)
        assertTrue(played().isEmpty())
    }

    private fun reads(channel: String) = core.requests.count { it.first.requestUrl!!.queryParameter("channel") == channel }

    /** #2058: swiped back from someone's page, 关注 is there again as it was, then 我的, and neither is read anew. */
    @Test fun swipingBackGoesStepByStepWithoutReadingAgain() {
        val vm = open()
        tap("关注")
        core.await { vm.feeds["douyin/me:following"]?.load is Load.Ready }
        tap("直播中 1")
        compose.onNodeWithText("山野食堂").assertDoesNotExist()
        compose.saveUiCapture("2058-on-air")
        tap("全部")
        tap("山野食堂")
        core.await { vm.remote == RemoteState.CreatorSheet }
        compose.onRoot().performTouchInput { swipe(Offset(4f, centerY), Offset(width * 0.9f, centerY), durationMillis = 200) }
        core.await { vm.remote is RemoteState.Browse }
        compose.waitForIdle()
        compose.onNodeWithText("夜航的船长").assertIsDisplayed()

        compose.runOnUiThread { compose.activity.onBackPressedDispatcher.onBackPressed() }
        compose.waitForIdle()
        compose.saveUiCapture("2058-me-again")
        compose.onNodeWithText("编辑资料").assertIsDisplayed()
        tap("关注")
        compose.onNodeWithText("夜航的船长").assertIsDisplayed()
        assertEquals(1, reads("me:following"))
        assertEquals(1, reads("me:posts"))
    }

    @Test fun followersAreAListAndLikesAreATotal() {
        val vm = open()
        tap("粉丝")
        core.await { vm.feeds["douyin/me:followers"]?.load is Load.Ready }
        compose.saveUiCapture("1986-followers")
        tap("小满")
        assertEquals("sec-f", vm.creator?.authorId)
    }

    @Test fun likesSayTheTotalAndHistoryPlays() {
        val vm = open()
        tap("获赞")
        compose.onNodeWithText("「阿岚」共获得 98.5万 个赞").assertIsDisplayed()
        compose.saveUiCapture("1986-likes")
        compose.onNodeWithText("知道了").performClick()
        compose.waitForIdle()

        compose.onNodeWithText("观看历史").performClick()
        core.await { vm.feeds["douyin/me:history"]?.load is Load.Ready }
        compose.waitForIdle()
        compose.saveUiCapture("1986-history")
        vm.feeds["douyin/me:history"]!!.load.valueOrNull!!.items.let { items -> compose.runOnUiThread { vm.openCard(items[1], items, "douyin/me:history") } }
        core.await { played().isNotEmpty() }
        assertTrue(played().first(), "me:history-2" in played().first())

        compose.runOnUiThread { vm.myPage.mode = Mode.TIKTOK } // it keeps no history to show
        assertEquals("posts", vm.myPage.list.id)
    }
}
