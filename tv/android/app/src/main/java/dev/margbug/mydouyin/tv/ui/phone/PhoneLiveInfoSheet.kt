package dev.margbug.mydouyin.tv.ui.phone

import android.os.SystemClock
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Shadow
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.margbug.mydouyin.tv.core.PlaySession
import dev.margbug.mydouyin.tv.player.LiveInfoGroup
import dev.margbug.mydouyin.tv.player.LiveRateMeter
import dev.margbug.mydouyin.tv.player.LiveRates
import dev.margbug.mydouyin.tv.player.LiveSample
import dev.margbug.mydouyin.tv.player.LiveStreamState
import dev.margbug.mydouyin.tv.player.PlaybackController
import dev.margbug.mydouyin.tv.player.liveInfoGroups
import dev.margbug.mydouyin.tv.ui.designsystem.PhoneText
import dev.margbug.mydouyin.tv.ui.designsystem.PhoneTypography
import kotlinx.coroutines.delay

internal const val LIVE_INFO_TAG = "phone_live_info"

/** 直播信息: what the stream playing is made of and how it arrives, read again each second (#1944). */
@Composable
internal fun PhoneLiveInfoOverlay(pb: PlaybackController, s: PlaySession) {
    var groups by remember(s.sessionId) { mutableStateOf(liveInfoGroups(s, LiveStreamState(), LiveRates())) }
    LaunchedEffect(pb, s) {
        val meter = LiveRateMeter()
        while (true) {
            val st = pb.liveStreamState()
            if (st != null) {
                val sample = LiveSample(SystemClock.elapsedRealtime(), pb.traffic.bytes, st.bufferedMs, pb.isPlaying, st.rendered, st.dropped)
                groups = liveInfoGroups(s, st, meter.add(sample))
            }
            delay(1_000)
        }
    }
    LiveInfoRows(groups)
}

@Composable
internal fun LiveInfoRows(groups: List<LiveInfoGroup>) {
    val style = PhoneTypography.meta.copy(fontSize = 10.sp, lineHeight = 13.sp, shadow = Shadow(Color.Black, blurRadius = 4f))
    Column(Modifier.testTag(LIVE_INFO_TAG).padding(start = 10.dp, top = 48.dp, end = 10.dp)) {
        groups.forEach { group ->
            group.rows.filter { it.second != "—" }.chunked(2).forEach { pair ->
                PhoneText(pair.joinToString("   ") { (key, value) -> "$key $value" }, style = style, color = Color.White, maxLines = 1)
            }
        }
    }
}
