package com.fanjv.netproxy.feature.backup.data

import android.content.Context
import com.fanjv.netproxy.core.api.ModuleApiClient
import com.fanjv.netproxy.feature.backup.model.BackupArchiveTooLargeException
import com.fanjv.netproxy.feature.backup.model.BackupConfig
import com.fanjv.netproxy.feature.backup.model.BackupEmptyFileException
import com.fanjv.netproxy.feature.backup.model.BackupPreview
import com.fanjv.netproxy.feature.backup.model.BackupPushResult
import com.fanjv.netproxy.feature.backup.model.BackupRestoreResult
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.MAX_BACKUP_UPLOAD_BYTES
import com.fanjv.netproxy.feature.backup.model.PublicWebDavConfig
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshotList
import com.fanjv.netproxy.feature.backup.model.isValidSnapshotFilename
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.put
import java.io.File
import java.io.IOException
import java.util.concurrent.atomic.AtomicReference

internal class BackupRepository(
    private val client: ModuleApiClient,
    private val exportsDir: File,
) {
    constructor(client: ModuleApiClient, context: Context) :
        this(client, File(context.applicationContext.cacheDir, "backups"))

    suspend fun readConfig(): PublicWebDavConfig = client.read<BackupConfig>("/backup/config").webdav

    suspend fun saveConfig(patch: JsonObject): PublicWebDavConfig =
        decode<BackupConfig>(client.put("/backup/config", patch).data).webdav

    suspend fun testWebDav(patch: JsonObject? = null): PublicWebDavConfig {
        val response = if (patch == null) client.post("/backup/test", mutation = false)
        else client.post("/backup/test", body = patch, mutation = false)
        return decode<BackupConfig>(response.data).webdav
    }

    suspend fun exportToTempFile(sections: Collection<BackupSection>): File {
        val normalized = sectionNames(sections)
        val target = AtomicReference<File?>(null)
        try {
            return withContext(Dispatchers.IO) {
                if (!exportsDir.isDirectory && !exportsDir.mkdirs() && !exportsDir.isDirectory) {
                    throw IOException("无法创建备份缓存目录")
                }
                val cutoff = System.currentTimeMillis() - EXPORT_MAX_AGE_MS
                exportsDir.listFiles()?.forEach { file ->
                    if (file.isFile && file.name.startsWith(EXPORT_PREFIX) && file.name.endsWith(".zip") &&
                        file.lastModified() in 1L until cutoff
                    ) file.delete()
                }

                val file = File.createTempFile(EXPORT_PREFIX, ".zip", exportsDir)
                target.set(file)
                try {
                    client.download("/backup/export", sectionsQuery(normalized), file, expectedContentType = ZIP_MEDIA_TYPE)
                    if (!file.isFile || file.length() == 0L) throw IOException("备份导出文件为空")
                    file
                } catch (error: Throwable) {
                    target.getAndSet(null)?.delete()
                    throw error
                }
            }
        } catch (error: Throwable) {
            // IO 段返回时仍可能被取消，临时文件尚未交付给调用方。
            withContext(NonCancellable + Dispatchers.IO) { target.getAndSet(null)?.delete() }
            throw error
        }
    }

    suspend fun previewLocal(zipBytes: ByteArray): BackupPreview {
        validateUpload(zipBytes)
        return decode(client.upload("/backup/preview", ZIP_MEDIA_TYPE, zipBytes, mutation = false).data)
    }

    suspend fun previewRemote(name: String): BackupPreview {
        validateName(name)
        val body = buildJsonObject { put("remote", name) }
        return decode(client.post("/backup/preview", body, mutation = false).data)
    }

    suspend fun importLocal(zipBytes: ByteArray, sections: Collection<BackupSection>): BackupRestoreResult {
        validateUpload(zipBytes)
        val query = sectionsQuery(sectionNames(sections))
        return decode(client.upload("/backup/import", ZIP_MEDIA_TYPE, zipBytes, mutation = true, query = query).data)
    }

    suspend fun pushRemote(sections: Collection<BackupSection>): BackupPushResult {
        val normalized = sectionNames(sections)
        val body = buildJsonObject { put("sections", sectionArray(normalized)) }
        return decode(client.post("/backup/remote/push", body).data)
    }

    suspend fun listRemote(): List<RemoteSnapshot> = client.read<RemoteSnapshotList>("/backup/remote/list").snapshots

    suspend fun pullRemote(name: String, sections: Collection<BackupSection>): BackupRestoreResult {
        validateName(name)
        val normalized = sectionNames(sections)
        val body = buildJsonObject {
            put("name", name)
            put("sections", sectionArray(normalized))
        }
        return decode(client.post("/backup/remote/pull", body).data)
    }

    suspend fun deleteRemote(name: String) {
        validateName(name)
        client.delete("/backup/remote/$name")
    }

    private inline fun <reified T> decode(data: JsonElement): T =
        client.json.decodeFromJsonElement(data)

    private fun sectionNames(sections: Collection<BackupSection>): List<String> =
        BackupSection.normalize(sections).map { it.wireName }.also {
            require(it.isNotEmpty()) { "至少选择一个备份分项" }
        }

    private fun sectionsQuery(names: List<String>): Map<String, String> = mapOf("sections" to names.joinToString(","))

    private fun sectionArray(names: List<String>): JsonArray = JsonArray(names.map { JsonPrimitive(it) })

    private fun validateName(name: String) {
        require(isValidSnapshotFilename(name)) { "快照文件名无效" }
    }

    private fun validateUpload(bytes: ByteArray) {
        if (bytes.isEmpty()) throw BackupEmptyFileException()
        if (bytes.size > MAX_BACKUP_UPLOAD_BYTES) throw BackupArchiveTooLargeException()
    }

    private companion object {
        const val EXPORT_PREFIX = "netproxy-backup-"
        const val EXPORT_MAX_AGE_MS = 24 * 60 * 60 * 1000L
        const val ZIP_MEDIA_TYPE = "application/zip"
    }
}
