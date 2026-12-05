package com.fanjv.netproxy.feature.backup.presentation

import com.fanjv.netproxy.feature.backup.model.BackupPreview
import com.fanjv.netproxy.feature.backup.model.BackupPushResult
import com.fanjv.netproxy.feature.backup.model.BackupRestoreResult
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.PublicWebDavConfig
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavValidationError

internal enum class BackupOperation {
    SAVING_CONFIG, TESTING_WEBDAV, PUSHING_REMOTE, EXPORTING_LOCAL,
    PREVIEWING_LOCAL, PREVIEWING_REMOTE, RESTORING, DELETING_SNAPSHOT,
}

internal sealed interface RestoreSource {
    data class Local(val bytes: ByteArray, val displayName: String? = null) : RestoreSource {
        override fun equals(other: Any?): Boolean =
            other is Local && displayName == other.displayName && bytes.contentEquals(other.bytes)

        override fun hashCode(): Int = 31 * bytes.contentHashCode() + (displayName?.hashCode() ?: 0)

        override fun toString(): String = "Local(size=${bytes.size})"
    }

    data class Remote(val name: String) : RestoreSource
}

internal data class RestorePreviewState(
    val source: RestoreSource,
    val preview: BackupPreview,
    val selectedSections: Set<BackupSection>,
) {
    val availableSections: List<BackupSection> get() = preview.manifest.parsedSections
}

internal sealed interface BackupNotice {
    data object ConfigSaved : BackupNotice
    data object ConnectionSucceeded : BackupNotice
    data class PushSucceeded(val result: BackupPushResult) : BackupNotice
    data object ExportSucceeded : BackupNotice
    data class RestoreSucceeded(val result: BackupRestoreResult) : BackupNotice
    data class SnapshotDeleted(val name: String) : BackupNotice
    data object SelectAtLeastOneSection : BackupNotice
    data object ArchiveTooLarge : BackupNotice
    data object EmptyArchive : BackupNotice
    data class ValidationError(val error: WebDavValidationError) : BackupNotice
    data class CleanupUnconfirmed(val message: String) : BackupNotice
    data class ApiError(val code: String?, val message: String, val cause: String? = null) : BackupNotice
}

internal data class BackupUiState(
    val loadingConfig: Boolean = true,
    val hasLoadedConfig: Boolean = false,
    val configLoadError: String? = null,
    val config: PublicWebDavConfig = PublicWebDavConfig(),
    val draft: WebDavDraft = WebDavDraft(),
    val selectedSections: Set<BackupSection> = BackupSection.allOrdered.toSet(),
    val snapshots: List<RemoteSnapshot> = emptyList(),
    val loadingSnapshots: Boolean = false,
    val snapshotsLoaded: Boolean = false,
    val snapshotsError: String? = null,
    val activeOperation: BackupOperation? = null,
    val previewingSnapshot: String? = null,
    val restorePreview: RestorePreviewState? = null,
    val deleteCandidate: RemoteSnapshot? = null,
    val notice: BackupNotice? = null,
    val noticeId: Long = 0L,
) {
    val isBusy: Boolean get() = activeOperation != null
    val hasUnsavedDraftChanges: Boolean get() = draft.hasUnsavedChanges(config)
}
