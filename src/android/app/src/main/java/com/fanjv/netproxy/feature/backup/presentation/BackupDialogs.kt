package com.fanjv.netproxy.feature.backup.presentation

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.input.InputTransformation
import androidx.compose.foundation.text.input.OutputTransformation
import androidx.compose.foundation.text.input.TextFieldLineLimits
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.foundation.text.input.setTextAndPlaceCursorAtEnd
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.fanjv.netproxy.R
import com.fanjv.netproxy.core.ui.component.AppBarButton
import com.fanjv.netproxy.core.ui.component.AppBottomSheet
import com.fanjv.netproxy.core.ui.component.AppDialog
import com.fanjv.netproxy.core.ui.component.AppDialogButton
import com.fanjv.netproxy.core.ui.component.AppDropdown
import com.fanjv.netproxy.core.ui.component.DialogActionRole
import com.fanjv.netproxy.core.ui.component.WarningCard
import com.fanjv.netproxy.core.ui.component.dialogTextFieldColors
import com.fanjv.netproxy.core.ui.formatBytes
import com.fanjv.netproxy.feature.backup.model.PublicWebDavConfig
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavProxyMode
import top.yukonga.miuix.kmp.basic.Icon
import top.yukonga.miuix.kmp.basic.InfiniteProgressIndicator
import top.yukonga.miuix.kmp.basic.Text
import top.yukonga.miuix.kmp.glass.GlassTextField
import top.yukonga.miuix.kmp.icon.MiuixIcons
import top.yukonga.miuix.kmp.icon.symbol.Close1
import top.yukonga.miuix.kmp.preference.CheckboxLocation
import top.yukonga.miuix.kmp.preference.CheckboxPreference
import top.yukonga.miuix.kmp.symbol.toImageVector
import top.yukonga.miuix.kmp.theme.MiuixTheme

private val PasswordOutputTransformation = OutputTransformation {
    for (index in 0 until length) replace(index, index + 1, "\u2022")
}

private val MaxSnapshotsInputTransformation = InputTransformation {
    if (length > 2 || asCharSequence().any { !it.isDigit() }) revertAllChanges()
}

@Composable
internal fun WebDavConfigDialog(
    show: Boolean,
    sessionKey: Int,
    state: BackupUiState,
    viewModel: BackupViewModel,
    onClose: () -> Unit,
) {
    val config: PublicWebDavConfig = state.config
    val urlState = rememberTextFieldState()
    val directoryState = rememberTextFieldState()
    val usernameState = rememberTextFieldState()
    val maxSnapshotsState = rememberTextFieldState()
    val passwordState = remember { TextFieldState() }
    var clearPassword by rememberSaveable { mutableStateOf(false) }
    var proxyMode by rememberSaveable { mutableStateOf(WebDavProxyMode.AUTO) }
    var initializedSession by rememberSaveable { mutableIntStateOf(0) }
    LaunchedEffect(sessionKey) {
        if (sessionKey <= 0 || sessionKey == initializedSession) return@LaunchedEffect
        val initial = WebDavDraft.fromConfig(config)
        urlState.setTextAndPlaceCursorAtEnd(initial.url)
        directoryState.setTextAndPlaceCursorAtEnd(initial.directory)
        usernameState.setTextAndPlaceCursorAtEnd(initial.username)
        passwordState.setTextAndPlaceCursorAtEnd("")
        clearPassword = false
        proxyMode = initial.proxyMode
        maxSnapshotsState.setTextAndPlaceCursorAtEnd(initial.maxSnapshotsText)
        initializedSession = sessionKey
    }
    val urlText = urlState.text.toString()
    val isPlaintextHttp = urlText.trim().startsWith("http://", ignoreCase = true)
    fun buildDraft(): WebDavDraft = WebDavDraft(
        url = urlState.text.toString(),
        directory = directoryState.text.toString(),
        username = usernameState.text.toString(),
        passwordInput = passwordState.text.toString(),
        clearPassword = clearPassword,
        proxyMode = proxyMode,
        maxSnapshotsText = maxSnapshotsState.text.toString(),
    )

    val saving = state.activeOperation == BackupOperation.SAVING_CONFIG
    val testing = state.activeOperation == BackupOperation.TESTING_WEBDAV
    val busy = state.isBusy
    val openedNoticeId = remember(sessionKey) { state.noticeId }
    var inlineNotice by remember(sessionKey) { mutableStateOf<Pair<String, Boolean>?>(null) }
    val hasFreshNotice = show && state.noticeId > openedNoticeId && state.notice != null
    val freshNotice = if (hasFreshNotice) resolveBackupNotice(state.notice) else null
    val displayedNotice = if (hasFreshNotice && state.notice != BackupNotice.ConfigSaved) freshNotice else inlineNotice
    LaunchedEffect(show, sessionKey, state.noticeId) {
        if (!show || state.noticeId <= openedNoticeId) return@LaunchedEffect
        when (state.notice) {
            null -> Unit
            BackupNotice.ConfigSaved -> {
                passwordState.setTextAndPlaceCursorAtEnd("")
                clearPassword = false
                onClose()
            }
            else -> {
                inlineNotice = freshNotice
                viewModel.clearNotice()
            }
        }
    }
    val dismiss: () -> Unit = {
        if (!saving) {
            passwordState.setTextAndPlaceCursorAtEnd("")
            viewModel.updateDraft { WebDavDraft.fromConfig(config) }
            onClose()
        }
    }

    AppBottomSheet(
        show = show,
        title = stringResource(R.string.backup_webdav_settings),
        onDismissRequest = dismiss,
        allowDismiss = !saving,
        startAction = {
            AppBarButton(onClick = dismiss, enabled = !saving) {
                Icon(MiuixIcons.Symbol.Close1.toImageVector(), stringResource(R.string.common_cancel))
            }
        },
    ) {
        val sheetFocus = LocalFocusManager.current
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(
                modifier = Modifier.fillMaxWidth().weight(1f, fill = false).verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                WebDavField(urlState, stringResource(R.string.backup_webdav_url), !saving, KeyboardType.Uri)
                if (isPlaintextHttp) {
                    WarningCard(stringResource(R.string.backup_webdav_plaintext_warning), Modifier.fillMaxWidth())
                }
                WebDavField(directoryState, stringResource(R.string.backup_webdav_directory), !saving)
                WebDavField(usernameState, stringResource(R.string.backup_webdav_username), !saving)
                WebDavField(
                    passwordState, stringResource(R.string.backup_webdav_password),
                    !saving && !clearPassword, KeyboardType.Password, PasswordOutputTransformation,
                )
                if (config.hasPassword) {
                    BackupSupportingText(stringResource(
                        if (clearPassword) R.string.backup_password_will_clear else R.string.backup_password_keep,
                    ))
                    CheckboxPreference(
                        title = stringResource(R.string.backup_password_clear),
                        checked = clearPassword,
                        enabled = !saving,
                        checkboxLocation = CheckboxLocation.End,
                        insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                        onCheckedChange = { checked ->
                            clearPassword = checked
                            if (checked) passwordState.setTextAndPlaceCursorAtEnd("")
                        },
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
                    selectedIndex = modes.indexOf(proxyMode),
                    enabled = !saving,
                    insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                    onSelectedIndexChange = { proxyMode = modes[it] },
                )
                WebDavField(
                    maxSnapshotsState, stringResource(R.string.backup_webdav_max_snapshots), !saving, KeyboardType.Number,
                    inputTransformation = MaxSnapshotsInputTransformation,
                )
                BackupSupportingText(stringResource(R.string.backup_webdav_max_snapshots_summary))
            }
            Box(
                modifier = Modifier.fillMaxWidth().heightIn(min = 24.dp, max = 96.dp),
                contentAlignment = Alignment.CenterStart,
            ) {
                when {
                    testing || saving -> InfiniteProgressIndicator(size = 18.dp)
                    displayedNotice != null -> Box(Modifier.fillMaxWidth().verticalScroll(rememberScrollState())) {
                        BackupInlineNotice(displayedNotice.first, displayedNotice.second)
                    }
                }
            }
            Row(
                modifier = Modifier.fillMaxWidth().padding(bottom = 12.dp),
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                AppDialogButton(
                    text = stringResource(R.string.backup_webdav_test),
                    modifier = Modifier.weight(1f),
                    enabled = !saving && urlText.isNotBlank(),
                    onClick = {
                        if (!busy) {
                            sheetFocus.clearFocus()
                            viewModel.testWebDavConnection(buildDraft())
                        }
                    },
                )
                AppDialogButton(
                    text = stringResource(R.string.save_text),
                    modifier = Modifier.weight(1f),
                    enabled = !saving,
                    role = DialogActionRole.Primary,
                    onClick = {
                        if (!busy) {
                            sheetFocus.clearFocus()
                            viewModel.saveWebDavConfig(buildDraft())
                        }
                    },
                )
            }
        }
    }
}

@Composable
private fun WebDavField(
    state: TextFieldState,
    label: String,
    enabled: Boolean,
    keyboardType: KeyboardType = KeyboardType.Text,
    outputTransformation: OutputTransformation? = null,
    inputTransformation: InputTransformation? = null,
) {
    GlassTextField(
        state = state,
        label = label,
        colors = dialogTextFieldColors(),
        enabled = enabled,
        modifier = Modifier.fillMaxWidth(),
        lineLimits = TextFieldLineLimits.SingleLine,
        keyboardOptions = KeyboardOptions(keyboardType = keyboardType, autoCorrectEnabled = false),
        inputTransformation = inputTransformation,
        outputTransformation = outputTransformation,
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
    val hasFreshError = show && state.noticeId > openedNoticeId && isError
    val displayedError = if (hasFreshError) message else inlineError
    LaunchedEffect(show, state.noticeId) {
        if (hasFreshError) {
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
                            checkboxLocation = CheckboxLocation.End,
                            insideMargin = PaddingValues(horizontal = 0.dp, vertical = 8.dp),
                            onCheckedChange = { viewModel.toggleRestoreSection(section) },
                        )
                    }
                }
                WarningCard(stringResource(R.string.backup_restore_warning), Modifier.fillMaxWidth())
            }
            BackupDialogStatus(restoring, displayedError)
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
    val hasFreshError = show && state.noticeId > openedNoticeId && isError
    val displayedError = if (hasFreshError) message else inlineError
    LaunchedEffect(show, state.noticeId) {
        if (hasFreshError) {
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
            BackupDialogStatus(deleting, displayedError)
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
private fun BackupDialogStatus(busy: Boolean, error: String?) {
    if (!busy && error == null) return
    Box(
        modifier = Modifier.fillMaxWidth().heightIn(min = 24.dp, max = 96.dp),
        contentAlignment = Alignment.CenterStart,
    ) {
        when {
            busy -> InfiniteProgressIndicator(size = 18.dp)
            error != null -> Box(Modifier.fillMaxWidth().verticalScroll(rememberScrollState())) {
                BackupInlineNotice(error, isError = true)
            }
        }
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
