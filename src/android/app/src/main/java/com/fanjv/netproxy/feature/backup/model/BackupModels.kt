package com.fanjv.netproxy.feature.backup.model

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import java.net.URI

internal const val MAX_BACKUP_UPLOAD_BYTES = 4 * 1024 * 1024
internal const val MAX_WEBDAV_SNAPSHOTS = 100
private val SNAPSHOT_FILENAME_REGEX = Regex("^netproxy-backup-[0-9]{8}-[0-9]{6}\\.zip$")

/** 远程快照名称必须可安全作为一个路径段使用。 */
internal fun isValidSnapshotFilename(name: String): Boolean = SNAPSHOT_FILENAME_REGEX.matches(name)

/** 顺序与归档清单和模块的分项顺序一致。 */
internal enum class BackupSection(val wireName: String) {
    SINGBOX_CONFIG("singbox_config"),
    RULES("rules"),
    INBOUND("inbound"),
    MODULE("module"),
    CATALOG("catalog");

    companion object {
        val allOrdered: List<BackupSection> = entries.toList()
        fun fromWireName(value: String): BackupSection? = entries.firstOrNull { it.wireName == value }
        fun normalize(sections: Collection<BackupSection>): List<BackupSection> = allOrdered.filter { it in sections }
    }
}

internal enum class WebDavProxyMode(val wireName: String) {
    AUTO("auto"),
    ALWAYS("always"),
    NEVER("never");

    companion object {
        fun fromWireName(value: String): WebDavProxyMode = entries.firstOrNull { it.wireName == value } ?: AUTO
    }
}

@Serializable
internal data class BackupConfig(val webdav: PublicWebDavConfig = PublicWebDavConfig())

/** 公开配置只包含密码是否已保存，不接收明文密码。 */
@Serializable
internal data class PublicWebDavConfig(
    val url: String = "",
    val directory: String = "",
    val username: String = "",
    @SerialName("has_password") val hasPassword: Boolean = false,
    @SerialName("plaintext_http") val plaintextHttp: Boolean = false,
    val configured: Boolean = false,
    @SerialName("proxy_mode") val proxyMode: String = "auto",
    @SerialName("max_snapshots") val maxSnapshots: Int = 0,
) {
    val proxyModeEnum: WebDavProxyMode get() = WebDavProxyMode.fromWireName(proxyMode)
}

@Serializable
internal data class BackupSummary(
    @SerialName("rule_files") val ruleFiles: Int = 0,
    @SerialName("local_rule_files") val localRuleFiles: Int = 0,
    @SerialName("remote_rule_files") val remoteRuleFiles: Int = 0,
    @SerialName("catalog_groups") val catalogGroups: Int = 0,
    @SerialName("catalog_nodes") val catalogNodes: Int = 0,
)

@Serializable
internal data class BackupManifest(
    val schema: Int = 1,
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("module_version") val moduleVersion: String = "",
    val sections: List<String> = emptyList(),
    val summary: BackupSummary = BackupSummary(),
) {
    val parsedSections: List<BackupSection> get() = BackupSection.normalize(sections.mapNotNull { BackupSection.fromWireName(it) })
}

@Serializable
internal data class BackupPreview(
    val manifest: BackupManifest = BackupManifest(),
    val files: Int = 0,
    val size: Long = 0L,
)

@Serializable
internal data class RemoteSnapshot(
    val name: String,
    val size: Long = 0L,
    @SerialName("modified_at") val modifiedAt: String = "",
    @SerialName("created_at") val createdAt: String = "",
)

@Serializable
internal data class RemoteSnapshotList(val snapshots: List<RemoteSnapshot> = emptyList())

@Serializable
internal data class BackupPushResult(
    val filename: String = "",
    val size: Long = 0L,
    val manifest: BackupManifest = BackupManifest(),
    val pruned: List<String> = emptyList(),
    val warnings: List<String> = emptyList(),
)

@Serializable
internal data class BackupRestoreResult(
    val sections: List<String> = emptyList(),
    @SerialName("was_running") val wasRunning: Boolean = false,
    val restarted: Boolean = false,
    @SerialName("rolled_back") val rolledBack: Boolean = false,
    val manifest: BackupManifest = BackupManifest(),
    val warnings: List<String> = emptyList(),
)

internal enum class WebDavValidationError {
    URL_REQUIRED, INVALID_URL, INVALID_DIRECTORY, INVALID_CREDENTIALS, INVALID_MAX_SNAPSHOTS,
}

/** 未提交的密码只留在内存草稿，且不进入状态的字符串表示。 */
internal data class WebDavDraft(
    val url: String = "",
    val directory: String = "",
    val username: String = "",
    val passwordInput: String = "",
    val clearPassword: Boolean = false,
    val proxyMode: WebDavProxyMode = WebDavProxyMode.AUTO,
    val maxSnapshotsText: String = "0",
) {
    companion object {
        fun fromConfig(config: PublicWebDavConfig): WebDavDraft = WebDavDraft(
            url = config.url,
            directory = config.directory,
            username = config.username,
            proxyMode = config.proxyModeEnum,
            maxSnapshotsText = config.maxSnapshots.toString(),
        )
    }

    fun withPasswordInput(value: String): WebDavDraft =
        copy(passwordInput = value, clearPassword = clearPassword && value.isEmpty())

    fun withClearPassword(clear: Boolean): WebDavDraft =
        copy(clearPassword = clear, passwordInput = if (clear) "" else passwordInput)

    val isPlaintextHttp: Boolean get() = url.trim().startsWith("http://", ignoreCase = true)

    fun parseMaxSnapshots(): Int? = maxSnapshotsText.trim().ifEmpty { "0" }.toIntOrNull()
        ?.takeIf { it in 0..MAX_WEBDAV_SNAPSHOTS }

    fun normalizedDirectory(): String = directory.split('/').filter { it.isNotEmpty() && it != "." }.joinToString("/")

    fun normalizedUrl(): String {
        val trimmed = url.trim()
        val path = parseUri(trimmed)?.rawPath.orEmpty()
        if (path.isEmpty()) return trimmed
        val withoutSuffix = trimmed.trimEnd('/')
        return if (path.all { it == '/' }) "$withoutSuffix/" else withoutSuffix
    }

    fun validate(requireUrl: Boolean = false): WebDavValidationError? {
        val trimmed = url.trim()
        if (trimmed.isEmpty()) {
            if (requireUrl) return WebDavValidationError.URL_REQUIRED
        } else {
            val uri = parseUri(trimmed)
            if (trimmed.any { it in "?#\\" || it.isISOControl() } || uri == null ||
                (!uri.scheme.equals("http", ignoreCase = true) && !uri.scheme.equals("https", ignoreCase = true)) ||
                uri.host.isNullOrEmpty() || uri.rawUserInfo != null || uri.path.orEmpty().any { it.isISOControl() }
            ) return WebDavValidationError.INVALID_URL
        }
        if (directory.any { it == '\\' || it.isISOControl() } || ".." in directory.split('/')) {
            return WebDavValidationError.INVALID_DIRECTORY
        }
        if (username.any { it in "\r\n\u0000" } || passwordInput.any { it in "\r\n\u0000" }) {
            return WebDavValidationError.INVALID_CREDENTIALS
        }
        if (parseMaxSnapshots() == null) return WebDavValidationError.INVALID_MAX_SNAPSHOTS
        return null
    }

    /** 模块拒绝 null；省略两个密码键表示保留现有密码。 */
    fun toPatchJson(): JsonObject = buildJsonObject {
        put("webdav", buildJsonObject {
            put("url", url.trim())
            put("directory", normalizedDirectory())
            put("username", username)
            put("proxy_mode", proxyMode.wireName)
            put("max_snapshots", parseMaxSnapshots() ?: 0)
            if (passwordInput.isNotEmpty()) put("password", passwordInput)
            else if (clearPassword) put("clear_password", true)
        })
    }

    fun hasUnsavedChanges(saved: PublicWebDavConfig): Boolean =
        normalizedUrl() != WebDavDraft(url = saved.url).normalizedUrl() ||
            normalizedDirectory() != saved.directory || username != saved.username ||
            proxyMode != saved.proxyModeEnum || parseMaxSnapshots() != saved.maxSnapshots ||
            passwordInput.isNotEmpty() || (clearPassword && saved.hasPassword)

    override fun toString(): String = "WebDavDraft(已隐藏内容)"

    private fun parseUri(value: String): URI? = try {
        URI(value)
    } catch (_: java.net.URISyntaxException) {
        null
    }
}

internal class BackupArchiveTooLargeException : IllegalArgumentException("备份文件超过 4 MiB 大小限制")
internal class BackupEmptyFileException : IllegalArgumentException("所选备份文件为空")
