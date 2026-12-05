package com.fanjv.netproxy.feature.backup.presentation

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.DpSize
import androidx.compose.ui.unit.dp
import com.fanjv.netproxy.R
import com.fanjv.netproxy.core.ui.component.AppDialog
import com.fanjv.netproxy.core.ui.component.AppDialogButton
import com.fanjv.netproxy.core.ui.component.AppDropdown
import com.fanjv.netproxy.core.ui.component.DialogActionRole
import com.fanjv.netproxy.core.ui.component.WarningCard
import com.fanjv.netproxy.core.ui.component.dialogTextFieldColors
import com.fanjv.netproxy.core.ui.formatBytes
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavProxyMode
import top.yukonga.miuix.kmp.basic.InfiniteProgressIndicator
import top.yukonga.miuix.kmp.basic.Text
import top.yukonga.miuix.kmp.glass.GlassTextField
import top.yukonga.miuix.kmp.preference.CheckboxPreference
import top.yukonga.miuix.kmp.theme.MiuixTheme

@Composable
internal fun WebDavConfigDialog(show: Boolean, state: BackupUiState, viewModel: BackupViewModel, onClose: () -> Unit) {
    val busy = state.isBusy
    val draft = state.draft
    val openedNoticeId = remember(show) { state.noticeId }
    var inlineNotice by remember(show) { mutableStateOf<Pair<String, Boolean>?>(null) }
    val resolved = resolveBackupNotice(state.notice)
    LaunchedEffect(show, state.noticeId) {
        if (!show || state.noticeId <= openedNoticeId) return@LaunchedEffect
        when (state.notice) {
            null -> Unit
            BackupNotice.ConfigSaved -> onClose()
            else -> {
                inlineNotice = resolved
                viewModel.clearNotice()
            }
        }
    }
    val dismiss: () -> Unit = {
        if (!busy) {
            viewModel.updateDraft { WebDavDraft.fromConfig(state.config) }
            onClose()
        }
    }

    AppDialog(
        show = show,
        title = stringResource(R.string.backup_webdav_settings),
        onDismissRequest = dismiss,
        insideMargin = DpSize(0.dp, 24.dp),
    ) {
        BoxWithConstraints(Modifier.fillMaxWidth().heightIn(max = 560.dp)) {
            val horizontalPadding = if (maxWidth < 340.dp) 14.dp else 20.dp
            Column(
                modifier = Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = horizontalPadding),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                WebDavField(draft.url, viewModel::setUrl, stringResource(R.string.backup_webdav_url), !busy, KeyboardType.Uri)
                if (draft.isPlaintextHttp) {
                    WarningCard(stringResource(R.string.backup_webdav_plaintext_warning), Modifier.fillMaxWidth())
                }
                WebDavField(draft.directory, viewModel::setDirectory, stringResource(R.string.backup_webdav_directory), !busy)
                WebDavField(draft.username, viewModel::setUsername, stringResource(R.string.backup_webdav_username), !busy)
                WebDavField(
                    draft.passwordInput, viewModel::setPasswordInput, stringResource(R.string.backup_webdav_password),
                    !busy && !draft.clearPassword, KeyboardType.Password, PasswordVisualTransformation(),
                )
                if (state.config.hasPassword) {
                    BackupSupportingText(stringResource(
                        if (draft.clearPassword) R.string.backup_password_will_clear else R.string.backup_password_keep,
                    ))
                    CheckboxPreference(
                        title = stringResource(R.string.backup_password_clear),
                        checked = draft.clearPassword,
                        enabled = !busy,
                        insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                        onCheckedChange = viewModel::setClearPassword,
                    )
                }
                val modes = WebDavProxyMode.entries
                AppDropdown(
                    title = stringResource(R.string.backup_webdav_proxy_mode),
                    items = modes.map { mode -> stringResource(when (mode) {
                        WebDavProxyMode.AUTO -> R.string.backup_proxy_auto
                        WebDavProxyMode.ALWAYS -> R.string.backup_proxy_always
                        WebDavProxyMode.NEVER -> R.string.backup_proxy_never
                    }) },
                    selectedIndex = modes.indexOf(draft.proxyMode),
                    enabled = !busy,
                    insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                    onSelectedIndexChange = { viewModel.setProxyMode(modes[it]) },
                )
                WebDavField(
                    draft.maxSnapshotsText, viewModel::setMaxSnapshotsText,
                    stringResource(R.string.backup_webdav_max_snapshots), !busy, KeyboardType.Number,
                )
                BackupSupportingText(stringResource(R.string.backup_webdav_max_snapshots_summary))
                inlineNotice?.let { (message, isError) -> BackupInlineNotice(message, isError) }
                BackupDialogProgress(busy)
                AppDialogButton(
                    text = stringResource(R.string.backup_webdav_test),
                    modifier = Modifier.fillMaxWidth(),
                    enabled = !busy && draft.url.isNotBlank(),
                    onClick = {
                        inlineNotice = null
                        viewModel.testWebDavConnection()
                    },
                )
                BackupDialogButtons(
                    cancelEnabled = !busy,
                    onCancel = dismiss,
                    confirmLabel = stringResource(R.string.save_text),
                    confirmEnabled = !busy,
                    confirmRole = DialogActionRole.Primary,
                    onConfirm = {
                        inlineNotice = null
                        viewModel.saveWebDavConfig()
                    },
                )
            }
        }
    }
}

@Composable
private fun WebDavField(
    value: String,
    onValueChange: (String) -> Unit,
    label: String,
    enabled: Boolean,
    keyboardType: KeyboardType = KeyboardType.Text,
    visualTransformation: VisualTransformation = VisualTransformation.None,
) {
    GlassTextField(
        value = value,
        onValueChange = onValueChange,
        label = label,
        colors = dialogTextFieldColors(),
        enabled = enabled,
        modifier = Modifier.fillMaxWidth(),
        maxLines = 1,
        keyboardOptions = KeyboardOptions(keyboardType = keyboardType, autoCorrectEnabled = false),
        visualTransformation = visualTransformation,
    )
}

@Composable
internal fun RestorePreviewDialog(
    show: Boolean,
    restore: RestorePreviewState,
    state: BackupUiState,
    viewModel: BackupViewModel,
    onDismissFinished: () -> Unit,
) {
    val restoring = state.activeOperation == BackupOperation.RESTORING
    val preview = restore.preview
    val manifest = preview.manifest
    val summary = manifest.summary
    val sourceName = when (val source = restore.source) {
        is RestoreSource.Local -> source.displayName?.takeIf(String::isNotBlank) ?: stringResource(R.string.backup_restore_local_source)
        is RestoreSource.Remote -> source.name
    }
    val (message, isError) = resolveBackupNotice(state.notice)
    val openedNoticeId = remember(show) { state.noticeId }
    var inlineError by remember(show) { mutableStateOf<String?>(null) }
    LaunchedEffect(show, state.noticeId) {
        if (!show || state.noticeId <= openedNoticeId) return@LaunchedEffect
        if (isError) {
            inlineError = message
            viewModel.clearNotice()
        }
    }
    AppDialog(
        show = show,
        title = stringResource(R.string.backup_restore_preview),
        onDismissRequest = viewModel::dismissRestorePreview,
        onDismissFinished = onDismissFinished,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Column(
                modifier = Modifier.fillMaxWidth().weight(1f, fill = false).heightIn(max = 440.dp)
                    .verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(stringResource(R.string.backup_restore_source, sourceName), style = MiuixTheme.textStyles.body1)
                if (manifest.createdAt.isNotBlank()) {
                    BackupSupportingText(stringResource(R.string.backup_restore_created, backupDate(manifest.createdAt)))
                }
                if (manifest.moduleVersion.isNotBlank()) {
                    BackupSupportingText(stringResource(R.string.backup_restore_version, manifest.moduleVersion))
                }
                BackupSupportingText(stringResource(R.string.backup_restore_files, preview.files, formatBytes(preview.size)))
                BackupSupportingText(stringResource(R.string.backup_restore_rules, summary.ruleFiles, summary.localRuleFiles, summary.remoteRuleFiles))
                BackupSupportingText(stringResource(R.string.backup_restore_catalog, summary.catalogGroups, summary.catalogNodes))
                Column {
                    restore.availableSections.forEach { section ->
                        CheckboxPreference(
                            title = backupSectionTitle(section),
                            checked = section in restore.selectedSections,
                            enabled = !restoring,
                            insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                            onCheckedChange = { viewModel.toggleRestoreSection(section) },
                        )
                    }
                }
                WarningCard(stringResource(R.string.backup_restore_warning), Modifier.fillMaxWidth())
            }
            inlineError?.let { BackupDialogError(it) }
            BackupDialogProgress(restoring)
            BackupDialogButtons(
                cancelEnabled = !restoring,
                onCancel = viewModel::dismissRestorePreview,
                confirmLabel = stringResource(R.string.backup_restore_confirm),
                confirmEnabled = !state.isBusy && restore.selectedSections.isNotEmpty(),
                confirmRole = DialogActionRole.Destructive,
                onConfirm = {
                    inlineError = null
                    viewModel.confirmRestore()
                },
            )
        }
    }
}

@Composable
internal fun DeleteSnapshotDialog(
    show: Boolean,
    snapshot: RemoteSnapshot,
    state: BackupUiState,
    viewModel: BackupViewModel,
    onDismissFinished: () -> Unit,
) {
    val deleting = state.activeOperation == BackupOperation.DELETING_SNAPSHOT
    val (message, isError) = resolveBackupNotice(state.notice)
    val openedNoticeId = remember(show) { state.noticeId }
    var inlineError by remember(show) { mutableStateOf<String?>(null) }
    LaunchedEffect(show, state.noticeId) {
        if (!show || state.noticeId <= openedNoticeId) return@LaunchedEffect
        if (isError) {
            inlineError = message
            viewModel.clearNotice()
        }
    }
    AppDialog(
        show = show,
        title = stringResource(R.string.backup_delete_title),
        summary = stringResource(R.string.backup_delete_summary, snapshot.name),
        onDismissRequest = viewModel::dismissDeleteSnapshot,
        onDismissFinished = onDismissFinished,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
            inlineError?.let { BackupDialogError(it) }
            BackupDialogProgress(deleting)
            BackupDialogButtons(
                cancelEnabled = !deleting,
                onCancel = viewModel::dismissDeleteSnapshot,
                confirmLabel = stringResource(R.string.common_delete),
                confirmEnabled = !state.isBusy,
                confirmRole = DialogActionRole.Destructive,
                onConfirm = {
                    inlineError = null
                    viewModel.confirmDeleteSnapshot()
                },
            )
        }
    }
}

@Composable
internal fun BackupInlineNotice(message: String, isError: Boolean) {
    Text(
        text = message,
        color = if (isError) MiuixTheme.colorScheme.error else MiuixTheme.colorScheme.primary,
        style = MiuixTheme.textStyles.body2,
    )
}

@Composable
private fun BackupDialogError(message: String) {
    Box(Modifier.fillMaxWidth().heightIn(max = 96.dp).verticalScroll(rememberScrollState())) {
        BackupInlineNotice(message, isError = true)
    }
}

@Composable
private fun BackupDialogProgress(busy: Boolean) {
    if (busy) Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        InfiniteProgressIndicator(Modifier.size(20.dp))
    }
}

@Composable
private fun BackupDialogButtons(
    cancelEnabled: Boolean,
    onCancel: () -> Unit,
    confirmLabel: String,
    confirmEnabled: Boolean,
    confirmRole: DialogActionRole,
    onConfirm: () -> Unit,
) {
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(12.dp)) {
        AppDialogButton(
            text = stringResource(R.string.common_cancel),
            onClick = onCancel,
            modifier = Modifier.weight(1f),
            enabled = cancelEnabled,
        )
        AppDialogButton(
            text = confirmLabel,
            onClick = onConfirm,
            modifier = Modifier.weight(1f),
            enabled = confirmEnabled,
            role = confirmRole,
        )
    }
}
