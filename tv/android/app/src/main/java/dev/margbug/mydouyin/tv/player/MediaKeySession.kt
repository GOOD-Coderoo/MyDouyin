package dev.margbug.mydouyin.tv.player

import android.content.Context
import android.media.MediaMetadata
import android.media.session.MediaSession
import android.media.session.PlaybackState
import android.os.Handler
import android.os.Looper

/**
 * Takes a headset's play and pause for what a phone plays on screen (#1999). Android hands a Bluetooth headset's
 * buttons to the app's media session alone, never to its activity, and [AudioPlaybackService] has one only for
 * the audio lane. Of two sessions the system picks the one that is playing, or played last.
 */
internal class MediaKeySession(
    private val context: Context,
    private val onPlay: () -> Unit,
    private val onPause: () -> Unit,
    private val onSkip: (Int) -> Unit,
) {
    private var shown: Triple<Boolean, String, Boolean>? = null

    internal var session: MediaSession? = null
        private set

    private val keys = object : MediaSession.Callback() {
        override fun onPlay() = this@MediaKeySession.onPlay()
        override fun onPause() = this@MediaKeySession.onPause()
        override fun onSkipToNext() = onSkip(1)
        override fun onSkipToPrevious() = onSkip(-1)
    }

    /** What is on now and whether it plays; null for [playing] when a headset has nothing to control. */
    fun update(playing: Boolean?, title: String = "", canSkip: Boolean = false) {
        if (playing == null) {
            session?.release()
            session = null
            shown = null
            return
        }
        val state = Triple(playing, title, canSkip)
        if (shown == state) return
        shown = state
        val skips = if (canSkip) PlaybackState.ACTION_SKIP_TO_NEXT or PlaybackState.ACTION_SKIP_TO_PREVIOUS else 0L
        val s = session ?: open().also { session = it }
        s.setMetadata(MediaMetadata.Builder().putString(MediaMetadata.METADATA_KEY_TITLE, title).build())
        s.setPlaybackState(
            PlaybackState.Builder()
                .setActions(PlaybackState.ACTION_PLAY or PlaybackState.ACTION_PAUSE or PlaybackState.ACTION_PLAY_PAUSE or skips)
                .setState(if (playing) PlaybackState.STATE_PLAYING else PlaybackState.STATE_PAUSED, PlaybackState.PLAYBACK_POSITION_UNKNOWN, 1f)
                .build(),
        )
        s.isActive = true
    }

    private fun open() = MediaSession(context, "mydouyin-keys").apply {
        // Before Android 8 a session gets no buttons without them.
        @Suppress("DEPRECATION")
        setFlags(MediaSession.FLAG_HANDLES_MEDIA_BUTTONS or MediaSession.FLAG_HANDLES_TRANSPORT_CONTROLS)
        setCallback(keys, Handler(Looper.getMainLooper()))
    }
}
