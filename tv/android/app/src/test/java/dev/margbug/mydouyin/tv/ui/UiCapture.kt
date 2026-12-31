package dev.margbug.mydouyin.tv.ui

import android.graphics.Bitmap
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.ComposeTestRule
import androidx.compose.ui.test.onRoot
import java.io.File

internal fun ComposeTestRule.saveUiCapture(name: String, node: () -> SemanticsNodeInteraction = { onRoot() }) {
    val directory = System.getenv("MYDOUYIN_SHOTS") ?: return
    val image = node().captureToImage().asAndroidBitmap()
    File(directory, "$name.png").outputStream().use { image.compress(Bitmap.CompressFormat.PNG, 100, it) }
}
