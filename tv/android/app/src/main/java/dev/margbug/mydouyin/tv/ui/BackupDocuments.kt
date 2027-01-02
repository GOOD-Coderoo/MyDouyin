package dev.margbug.mydouyin.tv.ui

import android.content.ActivityNotFoundException
import android.content.ContentResolver
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts.CreateDocument
import androidx.activity.result.contract.ActivityResultContracts.OpenDocument
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.runtime.Composable
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import dev.margbug.mydouyin.tv.AppActivity
import dev.margbug.mydouyin.tv.player.VideoOrientationStore
import java.io.ByteArrayOutputStream
import org.json.JSONObject

// Only preference namespaces. Bookmarks, reading positions, reservations, locks and login state stay local.
private val preferenceFiles = listOf("browsing", "sleep", "reader", "phone_live_layout", "tv_live_danmaku_sidebar", "player_video_orientation")

private fun portablePreference(file: String, key: String) = when (file) {
    "browsing" -> key != PREF_THEME_MODE && key != "hongguoReservations"
    "reader" -> !key.startsWith(READER_PREF_ANCHOR_PREFIX)
    "sleep" -> key != "lastDate"
    else -> true
}

internal fun Context.settingsDocument(core: String): String {
    val local = JSONObject()
    for (file in preferenceFiles) {
        val values = getSharedPreferences(file, Context.MODE_PRIVATE).all.filterKeys { portablePreference(file, it) }
        local.put(file, JSONObject(values))
    }
    return JSONObject(core).put("android", local).toString()
}

// JSON loses the distinction between Float, Int and Long. Restore the types the readers use.
internal fun Context.preparePreferences(data: String): List<android.content.SharedPreferences.Editor> {
    val local = JSONObject(data).optJSONObject("android") ?: return emptyList()
    return preferenceFiles.mapNotNull { file ->
        val values = local.optJSONObject(file) ?: return@mapNotNull null
        val prefs = getSharedPreferences(file, Context.MODE_PRIVATE)
        val edit = prefs.edit()
        for (key in prefs.all.keys) if (portablePreference(file, key) && !values.has(key)) edit.remove(key)
        for (key in values.keys()) {
            if (!portablePreference(file, key)) continue
            when (key) {
                "audioToneId" -> edit.putLong(key, values.getLong(key))
                "uiScale", "tvTextScale", "audioSpeed", "comic_night_dimmer", "portrait_stage_ratio", "landscape_sidebar_ratio",
                "overlay.topAlpha", "overlay.railAlpha", "overlay.captionAlpha", "overlay.controlsAlpha" -> edit.putFloat(key, values.getDouble(key).toFloat())
                "mobileDataMaxHeight", "tvSeekStepSec", "saveTitleMax", "minuteOfDay", "fontSp" -> edit.putInt(key, values.getInt(key))
                "hongguoStart", "douyinGridAspect", "saveNameTemplate", "douyinCity", "douyinRecommendOrient",
                "touchOrientation", "tvPlayerClock", "embeddedSubtitle", "tvLongVideoScale", "interfaceMode",
                "groupModes", "tvUpDownKeyBehavior", "tabLayouts", "modeOrder", "overlay.topBar", "overlay.progressColor",
                "paperTheme", "widthPreset", "readerMode", "lineHeight", "pageTransition", "autoScrollSpeed",
                "comic_reading_mode", "rotation", "mirror" -> edit.putString(key, values.getString(key))
                else -> if (key.startsWith("pluginVideoScale.") || key.startsWith("landscapeSwipe.") ||
                    (key.startsWith("quadrant.") && key != "quadrant.enabled")) {
                    edit.putString(key, values.getString(key))
                } else {
                    edit.putBoolean(key, values.getBoolean(key))
                }
            }
        }
        edit
    }
}

internal fun ContentResolver.readBackup(uri: Uri, maxMiB: Int): String =
    readDocument(uri, maxMiB, "备份文件").decodeToString(throwOnInvalidSequence = true)

/** The bytes of the document picked; [what] names it in errors. */
internal fun ContentResolver.readDocument(uri: Uri, maxMiB: Int, what: String): ByteArray {
    val input = openInputStream(uri) ?: error("无法读取$what")
    val bytes = ByteArrayOutputStream()
    input.use {
        val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
        while (true) {
            val n = it.read(buffer)
            if (n < 0) break
            require(bytes.size() + n <= maxMiB * 1024 * 1024) { "${what}超过 $maxMiB MB" }
            bytes.write(buffer, 0, n)
        }
    }
    return bytes.toByteArray()
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun BackupButtons(
    vm: AppViewModel,
    button: @Composable (String, () -> Unit) -> Unit,
    password: String? = null,
    clearPassword: () -> Unit = {},
) {
    val sessions = password != null
    val name = if (sessions) "登录会话" else "设置"
    val create = rememberLauncherForActivityResult(CreateDocument(if (sessions) "application/octet-stream" else "application/json")) { uri ->
        if (uri != null) vm.backupDocument(uri, true, password)
        clearPassword()
    }
    val context = LocalContext.current
    val open = rememberLauncherForActivityResult(OpenDocument()) { uri ->
        if (uri != null) vm.backupDocument(uri, false, password) {
            // A configuration change would retain the view model and its old preferences.
            VideoOrientationStore.invalidate()
            context.startActivity(Intent.makeRestartActivityTask(android.content.ComponentName(context, AppActivity::class.java)))
        }
        clearPassword()
    }
    fun pick(export: Boolean) {
        if (password != null && password.codePointCount(0, password.length) < 8) {
            vm.showToast("请先输入至少 8 个字符的会话口令")
            return
        }
        try {
            if (export) create.launch(if (sessions) "MyDouyin.mydouyin-sessions" else "mydouyin-settings.json")
            else open.launch(arrayOf("*/*"))
        } catch (_: ActivityNotFoundException) {
            vm.showToast("未找到系统文件选择器，请安装支持文档选择的文件管理器，或使用下方 WebDAV")
        } catch (_: SecurityException) {
            vm.showToast("无法访问系统文件选择器，请检查权限或使用下方 WebDAV")
        }
    }
    FlowRow(horizontalArrangement = Arrangement.spacedBy(10.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        button("导出$name") { pick(true) }
        button("导入$name") { pick(false) }
    }
}
