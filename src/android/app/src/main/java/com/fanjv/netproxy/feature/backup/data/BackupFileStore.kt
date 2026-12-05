package com.fanjv.netproxy.feature.backup.data

import android.content.Context
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.OpenableColumns
import com.fanjv.netproxy.feature.backup.model.BackupArchiveTooLargeException
import com.fanjv.netproxy.feature.backup.model.BackupEmptyFileException
import com.fanjv.netproxy.feature.backup.model.MAX_BACKUP_UPLOAD_BYTES
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.time.Instant
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import java.util.Locale

internal data class LocalBackupArchive(val bytes: ByteArray, val displayName: String? = null) {
    override fun equals(other: Any?): Boolean =
        other is LocalBackupArchive && bytes.contentEquals(other.bytes) && displayName == other.displayName

    override fun hashCode(): Int = 31 * bytes.contentHashCode() + displayName.hashCode()

    override fun toString(): String = "LocalBackupArchive(size=${bytes.size})"
}

internal class BackupFileStore(context: Context) {
    private val contentResolver = context.applicationContext.contentResolver

    suspend fun readZip(uri: Uri): ByteArray = withContext(Dispatchers.IO) { readZipFromUri(uri) }

    suspend fun readArchive(uri: Uri): LocalBackupArchive = withContext(Dispatchers.IO) {
        val bytes = readZipFromUri(uri)
        val displayName = runCatching {
            contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)
                ?.use { cursor ->
                    val column = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    if (column >= 0 && cursor.moveToFirst()) cursor.getString(column) else null
                }
        }.getOrNull()
        ensureActive()
        LocalBackupArchive(bytes, displayName)
    }

    private suspend fun readZipFromUri(uri: Uri): ByteArray =
        contentResolver.openInputStream(uri)?.use { readBoundedZip(it) } ?: error("无法读取所选文件")

    suspend fun copyTempFileToUri(source: File, uri: Uri) {
        try {
            withContext(Dispatchers.IO) {
                val descriptor = contentResolver.openFileDescriptor(uri, "rwt") ?: error("无法写入所选保存位置")
                ParcelFileDescriptor.AutoCloseOutputStream(descriptor).use { output ->
                    val count = source.inputStream().use { it.copyTo(output) }
                    output.flush()
                    if (count == 0L || count != source.length()) throw IOException("备份文件写入不完整")
                }
            }
        } finally {
            // 即使调用已取消、未进入 IO 段，也要回收交付的临时文件。
            withContext(NonCancellable + Dispatchers.IO) { source.delete() }
        }
    }

    companion object {
        private val exportTimestamp = DateTimeFormatter.ofPattern("yyyyMMdd-HHmmss", Locale.ROOT)
            .withZone(ZoneOffset.UTC)

        internal suspend fun readBoundedZip(input: InputStream, maxBytes: Int = MAX_BACKUP_UPLOAD_BYTES): ByteArray {
            require(maxBytes >= 0)
            val output = ByteArrayOutputStream()
            val buffer = ByteArray(8 * 1024)
            val context = currentCoroutineContext()
            while (true) {
                context.ensureActive()
                val read = input.read(buffer)
                if (read < 0) break
                if (read > maxBytes - output.size()) throw BackupArchiveTooLargeException()
                if (read == 0) {
                    // 部分文档提供方的流可能返回 0，不能原地无限循环。
                    val byte = input.read()
                    if (byte < 0) break
                    if (output.size() == maxBytes) throw BackupArchiveTooLargeException()
                    output.write(byte)
                } else {
                    output.write(buffer, 0, read)
                }
            }
            context.ensureActive()
            if (output.size() == 0) throw BackupEmptyFileException()
            return output.toByteArray()
        }

        internal fun suggestedExportFilename(now: Instant = Instant.now()): String =
            "netproxy-backup-${exportTimestamp.format(now)}.zip"
    }
}
