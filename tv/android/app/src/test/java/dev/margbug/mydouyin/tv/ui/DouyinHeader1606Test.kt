package dev.margbug.mydouyin.tv.ui

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import dev.margbug.mydouyin.tv.core.Mode
import org.junit.After
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/** #1606: 抖音's channel tabs sit in a row under the mode pill on an upright phone, and beside it in landscape. */
@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class DouyinHeader1606Test {
    @get:Rule
    val compose = createAndroidComposeRule<ComponentActivity>()
    private val core = PhoneTestCore(compose)

    @Before fun setUp() {
        core.start()
        core.route = { req, _ ->
            if (req.requestUrl!!.encodedPath != "/api/v1/modes/douyin/channels") null
            else PhoneTestCore.json(
                """{"channels":[{"id":"recommend","title":"推荐","kind":"short_feed"},{"id":"app","title":"App 推荐","kind":"short_feed"},
                    {"id":"picks","title":"精选","kind":"grid"},{"id":"follow","title":"关注","kind":"grid"},{"id":"follow_live","title":"关注直播","kind":"live"},
                    {"id":"live","title":"直播","kind":"live"},{"id":"history","title":"历史","kind":"grid"},{"id":"mine","title":"我的","kind":"mine"}]}""",
            )
        }
    }

    @After fun tearDown() = core.stop()

    private fun pill() = compose.onNodeWithContentDescription("切换平台", substring = true).getUnclippedBoundsInRoot()
    private fun action(label: String) = compose.onNodeWithContentDescription(label).getUnclippedBoundsInRoot()
    private fun tab(title: String) = compose.onNodeWithText(title).getUnclippedBoundsInRoot()

    private fun open() {
        val vm = core.readyVm(Mode.DOUYIN)
        compose.setContent { CompositionLocalProvider(LocalIsTv provides false) { AppRoot(vm) } }
        core.await { vm.immersiveBrowseChrome }
    }

    private fun assertTabsBelowThePill(fitting: List<String>) {
        open()
        val pill = pill()
        assertTrue("the actions clear the pill", action("切换到多视频网格").left >= pill.right)
        // A tab's text sits 8dp inside it, the pill 12dp inside the screen.
        assertTrue("the first title lines up with the pill", tab("推荐").left - pill.left in (-9).dp..1.dp)
        fitting.forEach { assertTrue(it, tab(it).top >= pill.bottom && tab(it).right <= action("搜索").right) }
        fitting.zipWithNext { a, b -> assertTrue("$a and $b", tab(a).right <= tab(b).left) }
    }

    @Test
    @Config(sdk = [35], qualifiers = "w320dp-h640dp-port-xhdpi")
    fun narrowPhone() = assertTabsBelowThePill(listOf("推荐", "App 推荐", "精选", "关注"))

    @Test
    @Config(sdk = [35], qualifiers = "w375dp-h812dp-port-xhdpi")
    fun regularPhone() = assertTabsBelowThePill(listOf("推荐", "App 推荐", "精选", "关注", "关注直播"))

    @Test
    @Config(sdk = [35], qualifiers = "w812dp-h375dp-land-xhdpi")
    fun landscapeKeepsOneRow() {
        open()
        val pill = pill()
        assertTrue(tab("推荐").left >= pill.right && tab("推荐").top < pill.bottom)
        assertTrue(tab("我的").right <= action("切换到多视频网格").left)
    }
}
