package dev.margbug.mydouyin.tv.player

import android.view.SurfaceView
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.assertIsFocused
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performKeyInput
import androidx.compose.ui.test.pressKey
import androidx.compose.ui.unit.dp
import androidx.core.view.allViews
import androidx.media3.common.VideoSize
import dev.margbug.mydouyin.tv.core.Mode
import dev.margbug.mydouyin.tv.core.PlayRequest
import dev.margbug.mydouyin.tv.core.PlaySession
import dev.margbug.mydouyin.tv.core.VideoScaleMode
import dev.margbug.mydouyin.tv.remote.KeyInput
import dev.margbug.mydouyin.tv.remote.LongPhase
import dev.margbug.mydouyin.tv.remote.RemoteKey
import dev.margbug.mydouyin.tv.remote.RemoteState
import dev.margbug.mydouyin.tv.remote.UiIntent
import dev.margbug.mydouyin.tv.ui.AppViewModel
import dev.margbug.mydouyin.tv.ui.CoreUi
import dev.margbug.mydouyin.tv.ui.LocalIsTv
import dev.margbug.mydouyin.tv.ui.awaitMain
import dev.margbug.mydouyin.tv.ui.runMain
import kotlinx.coroutines.test.TestScope
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/** The TV long player's 画面比例 (#1609), by remote. */
@OptIn(ExperimentalTestApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [28], qualifiers = "w960dp-h540dp-land-mdpi")
class TvLongPlayerOptionsTest {
    @get:Rule val compose = createAndroidComposeRule<ComponentActivity>()

    private val movie = PlaySession(sessionId = "movie", source = Mode.TVBOX, id = "pan::1", title = "电影", streamUrl = "")

    private fun viewModel(): AppViewModel {
        val app = compose.activity.application
        if (app.applicationInfo.nativeLibraryDir == null) app.applicationInfo.nativeLibraryDir = app.cacheDir.absolutePath
        return AppViewModel(app, sleepScope = TestScope()).also { vm -> compose.awaitMain { vm.core != CoreUi.Starting } }
    }

    private fun play(vm: AppViewModel) {
        compose.setContent {
            CompositionLocalProvider(LocalIsTv provides true) {
                Box(Modifier.size(960.dp, 540.dp)) { (vm.remote as? RemoteState.LongPlayer)?.let { LongPlayerScreen(vm, it) } }
            }
        }
        compose.runMain {
            vm.intent(UiIntent.PlayLong(live = false))
            vm.playback.applyOpenedState(movie, PlayRequest(movie.source, movie.id))
        }
    }

    private fun press(key: Key) {
        compose.onRoot().performKeyInput { pressKey(key) }
        compose.waitForIdle()
    }

    /** 菜单, → to [tab], ↓ to its row and to its start, → to [option], 确认. */
    private fun pick(vm: AppViewModel, tab: String, option: String, right: Int) {
        compose.runMain { vm.onKey(KeyInput(RemoteKey.MENU)) }
        compose.waitForIdle()
        repeat(drawerTabs(vm.playback.session!!).indexOfFirst { it.label == tab }) { press(Key.DirectionRight) }
        compose.onNode(hasText(tab) and hasClickAction()).assertIsFocused()
        press(Key.DirectionDown)
        repeat(4) { press(Key.DirectionLeft) }
        repeat(right) { press(Key.DirectionRight) }
        compose.onNode(hasText(option) and hasClickAction()).assertIsFocused()
        press(Key.DirectionCenter)
    }

    @Test
    fun scaleAppliesAtOnceAndOutlivesTheApp() {
        val vm = viewModel()
        play(vm)
        compose.runMain { vm.playback.onVideoSize(VideoSize(2560, 1080)) }
        fun size() = compose.runMain {
            compose.activity.window.decorView.allViews.single { it is SurfaceView }.let { it.width to it.height }
        }
        compose.waitForIdle()
        assertEquals(960 to 405, size())
        pick(vm, "画面比例", "铺满裁剪", right = 2)
        assertEquals(1280 to 540, size())
        assertEquals(LongPhase.Playing, (vm.remote as RemoteState.LongPlayer).phase)
        pick(vm, "画面比例", "拉伸填满", right = 3)
        assertEquals(960 to 540, size())
        assertEquals(VideoScaleMode.STRETCH_FILL, viewModel().tvLongVideoScale)
        assertEquals("short videos keep their own", VideoScaleMode.FIT_CENTER, vm.settings.shortVideoScale)
        assertFalse(DrawerTab.SCALE in drawerTabs(movie.copy(isLive = true)))
    }
}
