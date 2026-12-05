package com.fanjv.netproxy.feature.backup.presentation

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.fanjv.netproxy.core.api.ModuleApiException
import com.fanjv.netproxy.core.ui.userMessage
import com.fanjv.netproxy.feature.backup.data.BackupRepository
import com.fanjv.netproxy.feature.backup.data.LocalBackupArchive
import com.fanjv.netproxy.feature.backup.model.BackupArchiveTooLargeException
import com.fanjv.netproxy.feature.backup.model.BackupEmptyFileException
import com.fanjv.netproxy.feature.backup.model.BackupPreview
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.PublicWebDavConfig
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavProxyMode
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import java.io.File

internal class BackupViewModel(
    private val repository: BackupRepository,
    scope: CoroutineScope? = null,
) : ViewModel() {
    private val workScope = scope ?: viewModelScope
    private val mutableState = MutableStateFlow(BackupUiState())
    val state = mutableState.asStateFlow()

    private var configGeneration = 0L
    private var snapshotsGeneration = 0L

    fun loadInitial() {
        if (configGeneration == 0L) refreshAll()
    }

    fun refreshAll() {
        if (state.value.activeOperation == BackupOperation.SAVING_CONFIG) return
        val generation = ++configGeneration
        mutableState.update { it.copy(loadingConfig = true, configLoadError = null) }
        workScope.launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                val loaded = repository.readConfig()
                if (generation != configGeneration) return@launch
                mutableState.update {
                    it.copy(
                        hasLoadedConfig = true,
                        config = loaded,
                        draft = if (it.hasLoadedConfig && it.hasUnsavedDraftChanges) it.draft else WebDavDraft.fromConfig(loaded),
                    )
                }
                refreshSnapshotsFor(loaded)
            } catch (error: Exception) {
                if (error is CancellationException) throw error
                if (generation == configGeneration) mutableState.update { it.copy(configLoadError = error.userMessage()) }
            } finally {
                if (generation == configGeneration) mutableState.update { it.copy(loadingConfig = false) }
            }
        }
    }

    fun refreshSnapshots() {
        if (!state.value.config.configured) return
        val generation = ++snapshotsGeneration
        mutableState.update { it.copy(loadingSnapshots = true, snapshotsError = null) }
        workScope.launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                val snapshots = repository.listRemote()
                if (generation == snapshotsGeneration) mutableState.update {
                    it.copy(snapshots = snapshots, snapshotsLoaded = true)
                }
            } catch (error: Exception) {
                if (error is CancellationException) throw error
                if (generation == snapshotsGeneration) mutableState.update { it.copy(snapshotsError = error.userMessage()) }
            } finally {
                if (generation == snapshotsGeneration) mutableState.update { it.copy(loadingSnapshots = false) }
            }
        }
    }

    fun updateDraft(update: (WebDavDraft) -> WebDavDraft) {
        mutableState.update { state ->
            if (state.activeOperation == BackupOperation.SAVING_CONFIG) state else state.copy(draft = update(state.draft))
        }
    }

    fun setUrl(value: String) = updateDraft { it.copy(url = value) }
    fun setDirectory(value: String) = updateDraft { it.copy(directory = value) }
    fun setUsername(value: String) = updateDraft { it.copy(username = value) }
    fun setPasswordInput(value: String) = updateDraft { it.withPasswordInput(value) }
    fun setClearPassword(value: Boolean) = updateDraft { it.withClearPassword(value) }
    fun setProxyMode(value: WebDavProxyMode) = updateDraft { it.copy(proxyMode = value) }
    fun setMaxSnapshotsText(value: String) = updateDraft { it.copy(maxSnapshotsText = value) }

    fun toggleSection(section: BackupSection) {
        mutableState.update { it.copy(selectedSections = it.selectedSections.toggle(section)) }
    }

    fun saveWebDavConfig(draft: WebDavDraft = state.value.draft) {
        val current = state.value
        if (current.isBusy) return
        mutableState.update { it.copy(draft = draft) }
        draft.validate()?.let { return notify(BackupNotice.ValidationError(it)) }
        runOperation(BackupOperation.SAVING_CONFIG) {
            val saved = repository.saveConfig(draft.toPatchJson())
            // 写入前发出的读取结果不能覆盖已确认的新配置。
            configGeneration++
            mutableState.update {
                it.copy(
                    loadingConfig = false,
                    hasLoadedConfig = true,
                    configLoadError = null,
                    config = saved,
                    draft = WebDavDraft.fromConfig(saved),
                )
            }
            notify(BackupNotice.ConfigSaved)
            refreshSnapshotsFor(saved)
        }
    }

    fun testWebDavConnection(draft: WebDavDraft = state.value.draft) {
        val current = state.value
        if (current.isBusy) return
        mutableState.update { it.copy(draft = draft) }
        draft.validate(requireUrl = true)?.let { return notify(BackupNotice.ValidationError(it)) }
        runOperation(BackupOperation.TESTING_WEBDAV) {
            repository.testWebDav(draft.toPatchJson())
            notify(BackupNotice.ConnectionSucceeded)
        }
    }

    fun pushRemote() {
        val current = state.value
        if (current.isBusy) return
        val sections = current.selectedSections
        if (sections.isEmpty()) return notify(BackupNotice.SelectAtLeastOneSection)
        runOperation(BackupOperation.PUSHING_REMOTE) {
            notify(BackupNotice.PushSucceeded(repository.pushRemote(sections)))
            refreshSnapshots()
        }
    }

    fun exportLocal(saveTempFile: suspend (File) -> Unit) {
        val current = state.value
        if (current.isBusy) return
        val sections = current.selectedSections
        if (sections.isEmpty()) return notify(BackupNotice.SelectAtLeastOneSection)
        runOperation(BackupOperation.EXPORTING_LOCAL) {
            val file = repository.exportToTempFile(sections)
            try {
                saveTempFile(file)
            } finally {
                withContext(NonCancellable + Dispatchers.IO) { file.delete() }
            }
            notify(BackupNotice.ExportSucceeded)
        }
    }

    fun previewLocal(readBytes: suspend () -> ByteArray, displayName: String? = null) =
        previewLocalArchive { LocalBackupArchive(readBytes(), displayName) }

    fun previewLocalArchive(readArchive: suspend () -> LocalBackupArchive) {
        runOperation(BackupOperation.PREVIEWING_LOCAL) {
            val archive = readArchive()
            setRestorePreview(RestoreSource.Local(archive.bytes, archive.displayName), repository.previewLocal(archive.bytes))
        }
    }

    fun previewRemote(snapshot: RemoteSnapshot) {
        runOperation(BackupOperation.PREVIEWING_REMOTE) {
            mutableState.update { it.copy(previewingSnapshot = snapshot.name) }
            try {
                setRestorePreview(RestoreSource.Remote(snapshot.name), repository.previewRemote(snapshot.name))
            } finally {
                mutableState.update { it.copy(previewingSnapshot = null) }
            }
        }
    }

    fun toggleRestoreSection(section: BackupSection) {
        mutableState.update { state ->
            val restore = state.restorePreview
            if (state.activeOperation == BackupOperation.RESTORING || restore == null || section !in restore.availableSections) {
                state
            } else {
                state.copy(restorePreview = restore.copy(selectedSections = restore.selectedSections.toggle(section)))
            }
        }
    }

    fun dismissRestorePreview() {
        mutableState.update {
            if (it.activeOperation == BackupOperation.RESTORING) it else it.copy(restorePreview = null)
        }
    }

    fun confirmRestore() {
        val current = state.value
        if (current.isBusy) return
        val restore = current.restorePreview ?: return
        if (restore.selectedSections.isEmpty()) return notify(BackupNotice.SelectAtLeastOneSection)
        runOperation(BackupOperation.RESTORING) {
            val restored = when (val source = restore.source) {
                is RestoreSource.Local -> repository.importLocal(source.bytes, restore.selectedSections)
                is RestoreSource.Remote -> repository.pullRemote(source.name, restore.selectedSections)
            }
            mutableState.update { it.copy(restorePreview = null) }
            notify(BackupNotice.RestoreSucceeded(restored))
        }
    }

    fun requestDeleteSnapshot(snapshot: RemoteSnapshot) {
        mutableState.update {
            if (it.isBusy) it else it.copy(deleteCandidate = snapshot)
        }
    }

    fun dismissDeleteSnapshot() {
        mutableState.update {
            if (it.activeOperation == BackupOperation.DELETING_SNAPSHOT) it else it.copy(deleteCandidate = null)
        }
    }

    fun confirmDeleteSnapshot() {
        val snapshot = state.value.deleteCandidate ?: return
        runOperation(BackupOperation.DELETING_SNAPSHOT) {
            repository.deleteRemote(snapshot.name)
            // 删除前开始的列表读取可能仍包含该快照。
            snapshotsGeneration++
            mutableState.update {
                it.copy(
                    snapshots = it.snapshots.filterNot { item -> item.name == snapshot.name },
                    loadingSnapshots = false,
                    deleteCandidate = null,
                )
            }
            notify(BackupNotice.SnapshotDeleted(snapshot.name))
        }
    }

    fun clearNotice() {
        mutableState.update { it.copy(notice = null) }
    }

    private fun refreshSnapshotsFor(config: PublicWebDavConfig) {
        if (config.configured) {
            refreshSnapshots()
        } else {
            snapshotsGeneration++
            mutableState.update {
                it.copy(snapshots = emptyList(), loadingSnapshots = false, snapshotsLoaded = false, snapshotsError = null)
            }
        }
    }

    private fun setRestorePreview(source: RestoreSource, preview: BackupPreview) {
        mutableState.update {
            it.copy(restorePreview = RestorePreviewState(source, preview, preview.manifest.parsedSections.toSet()))
        }
    }

    private fun Set<BackupSection>.toggle(section: BackupSection): Set<BackupSection> =
        if (section in this) this - section else this + section

    private fun runOperation(operation: BackupOperation, block: suspend () -> Unit) {
        if (state.value.isBusy) return
        mutableState.update { it.copy(activeOperation = operation) }
        workScope.launch(start = CoroutineStart.UNDISPATCHED) {
            try {
                currentCoroutineContext().ensureActive()
                block()
            } catch (error: Exception) {
                notify(mapNotice(error))
            } finally {
                mutableState.update { if (it.activeOperation == operation) it.copy(activeOperation = null) else it }
            }
        }
    }

    private fun notify(notice: BackupNotice) {
        mutableState.update { it.copy(notice = notice, noticeId = it.noticeId + 1L) }
    }

    private fun mapNotice(error: Throwable): BackupNotice = when (error) {
        is CancellationException -> throw error
        is BackupArchiveTooLargeException -> BackupNotice.ArchiveTooLarge
        is BackupEmptyFileException -> BackupNotice.EmptyArchive
        is ModuleApiException -> when (error.resultCode) {
            "api.body_too_large" -> BackupNotice.ArchiveTooLarge
            "backup.cleanup_unconfirmed" -> BackupNotice.CleanupUnconfirmed(error.userMessage())
            else -> {
                val cause = ((error.data as? JsonObject)?.get("cause") as? JsonPrimitive)
                    ?.takeIf { it.isString }?.content?.takeIf { it.isNotBlank() }
                BackupNotice.ApiError(error.resultCode, error.userMessage(), cause)
            }
        }
        else -> BackupNotice.ApiError(null, error.userMessage())
    }
}
