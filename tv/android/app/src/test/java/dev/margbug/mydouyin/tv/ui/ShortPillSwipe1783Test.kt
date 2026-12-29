package dev.margbug.mydouyin.tv.ui

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import dev.margbug.mydouyin.tv.core.Aspect
import dev.margbug.mydouyin.tv.core.DanmakuInfo
import dev.margbug.mydouyin.tv.core.CoreJson
import dev.margbug.mydouyin.tv.core.FeedPage
import dev.margbug.mydouyin.tv.core.MediaCard
import dev.margbug.mydouyin.tv.core.Mode
import dev.margbug.mydouyin.tv.core.PlayRequest
import dev.margbug.mydouyin.tv.core.PlaySession
import dev.margbug.mydouyin.tv.ui.phone.SHORT_RAIL_TAG
import kotlinx.serialization.encodeToString
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowLooper

/** #1783: a swipe that starts on 弹 / 锁 / 横屏, or on the rail, steps the feed as one on the picture does; a tap still clicks. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "w390dp-h844dp-port-xhdpi")
class ShortPillSwipe1783Test {
    @get:Rule val compose = createAndroidComposeRule<ComponentActivity>()
    private val core = PhoneTestCore(compose)
    private val vms = mutableListOf<AppViewModel>()

    private fun card(i: Int) = MediaCard(Mode.DOUYIN, "d$i", "抖音短片$i", author = "作者$i", aspect = Aspect.VERTICAL, isVertical = true, durationSec = 15)

    @Before fun setUp() {
        core.start()
        core.route = { req, body ->
            val url = req.requestUrl!!
            when (url.encodedPath) {
                "/api/v1/modes/douyin/channels" -> PhoneTestCore.json("""{"channels":[{"id":"recommend","title":"推荐","kind":"short_feed"}]}""")
                "/api/v1/modes/douyin/feed" -> PhoneTestCore.json(CoreJson.encodeToString(FeedPage(items = (0 until 4).map(::card))))
                "/api/v1/play" -> {
                    val id = CoreJson.decodeFromString(PlayRequest.serializer(), body).id
                    PhoneTestCore.json(CoreJson.encodeToString(PlaySession("s-$id", Mode.DOUYIN, id, streamUrl = core.server.url("/$id.mp4").toString(), durationSec = 15, danmaku = DanmakuInfo(supported = true))))
                }
                "/api/v1/settings" -> if (req.method == "PUT") PhoneTestCore.json(body) else null
                else -> if (url.encodedPath.endsWith(".mp4")) PhoneTestCore.json("", 404) else null
            }
        }
    }

    @After fun tearDown() {
        compose.runMain { vms.forEach { it.playback.close() } }
        repeat(2) { ShadowLooper.idleMainLooper() }
        core.stop()
    }

    private fun open(): AppViewModel {
        val vm = core.readyVm(Mode.DOUYIN).also { vms += it }
        compose.runMain { vm.updateSettings { it.copy(danmakuEnabled = false) } } // flying danmaku never idle
        compose.setContent { CompositionLocalProvider(LocalIsTv provides false) { AppRoot(vm) } }
        core.await { vm.embeddedFeedKey == "douyin/recommend" && vm.playback.session?.id == "d0" }
        compose.idleMain()
        return vm
    }

    private fun SemanticsNodeInteraction.swipeUp() {
        performTouchInput {
            down(center)
            repeat(6) { moveBy(Offset(0f, -60f)) }
            up()
        }
        compose.idleMain()
    }

    @Test fun aSwipeFromThePillsOrTheRailStepsTheFeedAndClicksNothing() {
        val vm = open()
        val starts = listOf(
            { compose.onNodeWithContentDescription("弹幕") },
            { compose.onNodeWithContentDescription("锁定屏幕") },
            { compose.onNodeWithTag(SHORT_RAIL_TAG) },
        )
        starts.forEachIndexed { i, start ->
            start().swipeUp()
            core.await { vm.playbackQueue?.index == i + 1 && vm.playback.session?.id == "d${i + 1}" }
            compose.idleMain()
        }
        assertFalse("弹 stays off", vm.settings.danmakuEnabled)
        compose.onNodeWithContentDescription("锁定屏幕").assertExists()
    }

    @Test fun aTapOnAPillClicksItAndNeverReachesThePicture() {
        val vm = open()
        val playing = compose.runMain { vm.playback.player?.playWhenReady }
        compose.onNodeWithContentDescription("锁定屏幕").performClick()
        core.await { vm.toast?.message == "已锁定屏幕" }
        assertEquals(playing, compose.runMain { vm.playback.player?.playWhenReady })
        assertEquals("d0", vm.playback.session?.id)
    }
}
