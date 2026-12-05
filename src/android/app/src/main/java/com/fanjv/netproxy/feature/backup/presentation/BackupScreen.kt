package com.fanjv.netproxy.feature.backup.presentation

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalLocale
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.fanjv.netproxy.NetProxyApplication
import com.fanjv.netproxy.R
import com.fanjv.netproxy.core.di.netProxyViewModel
import com.fanjv.netproxy.core.ui.component.AdaptiveTopAppBar
import com.fanjv.netproxy.core.ui.component.AppBarButton
import com.fanjv.netproxy.core.ui.component.AppContentCard
import com.fanjv.netproxy.core.ui.component.AppSnackbarHost
import com.fanjv.netproxy.core.ui.component.BackIconButton
import com.fanjv.netproxy.core.ui.component.BlurredBar
import com.fanjv.netproxy.core.ui.component.CardItem
import com.fanjv.netproxy.core.ui.component.ContentStatus
import com.fanjv.netproxy.core.ui.component.SnackbarNoticeEffect
import com.fanjv.netproxy.core.ui.component.WarningCard
import com.fanjv.netproxy.core.ui.component.appBarOverscroll
import com.fanjv.netproxy.core.ui.component.groupedCardSection
import com.fanjv.netproxy.core.ui.component.rememberAppSnackbarHostState
import com.fanjv.netproxy.core.ui.component.rememberBlurBackdrop
import com.fanjv.netproxy.core.ui.formatBytes
import com.fanjv.netproxy.feature.backup.data.BackupFileStore
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.PublicWebDavConfig
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavValidationError
import kotlinx.coroutines.launch
import top.yukonga.miuix.kmp.basic.BasicComponent
import top.yukonga.miuix.kmp.basic.ButtonDefaults
import top.yukonga.miuix.kmp.basic.Icon
import top.yukonga.miuix.kmp.basic.IconButton
import top.yukonga.miuix.kmp.basic.InfiniteProgressIndicator
import top.yukonga.miuix.kmp.basic.MiuixScrollBehavior
import top.yukonga.miuix.kmp.basic.Scaffold
import top.yukonga.miuix.kmp.basic.Text
import top.yukonga.miuix.kmp.basic.TextButton
import top.yukonga.miuix.kmp.blur.layerBackdrop
import top.yukonga.miuix.kmp.icon.MiuixIcons
import top.yukonga.miuix.kmp.icon.symbol.Delete
import top.yukonga.miuix.kmp.icon.symbol.Refresh
import top.yukonga.miuix.kmp.preference.ArrowPreference
import top.yukonga.miuix.kmp.preference.CheckboxLocation
import top.yukonga.miuix.kmp.preference.CheckboxPreference
import top.yukonga.miuix.kmp.symbol.toImageVector
import top.yukonga.miuix.kmp.theme.MiuixTheme
import top.yukonga.miuix.kmp.utils.scrollEndHaptic
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

@Composable
internal fun BackupScreen(onBack: () -> Unit, viewModel: BackupViewModel = netProxyViewModel()) {
    val state by viewModel.state.collectAsStateWithLifecycle()
    val app = LocalContext.current.applicationContext as NetProxyApplication
    val fileStore = app.container.backupFileStore
    val scope = rememberCoroutineScope()
    val snackbarHostState = rememberAppSnackbarHostState()
    val scrollBehavior = MiuixScrollBehavior()
    val backdrop = rememberBlurBackdrop()
    val barColor = if (backdrop == null) MiuixTheme.colorScheme.surface else Color.Transparent
    var showWebDavDialog by rememberSaveable { mutableStateOf(false) }
    var webDavSession by rememberSaveable { mutableIntStateOf(0) }
    val interactive = !state.isBusy
    val enabled = interactive || showWebDavDialog || state.activeOperation == BackupOperation.TESTING_WEBDAV
    val refreshing = state.loadingConfig || state.loadingSnapshots
    val pickerError = stringResource(R.string.backup_picker_failed)

    val exportLauncher = rememberLauncherForActivityResult(ActivityResultContracts.CreateDocument("application/zip")) { uri ->
        if (uri != null && !state.isBusy) viewModel.exportLocal { fileStore.copyTempFileToUri(it, uri) }
    }
    val importLauncher = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri != null && !state.isBusy) viewModel.previewLocalArchive { fileStore.readArchive(uri) }
    }

    LaunchedEffect(Unit) { viewModel.loadInitial() }
    // 消费通知会将 notice 置空；不要因此卸载 effect，否则会取消正在展示的 Snackbar。
    if (!showWebDavDialog && state.restorePreview == null && state.deleteCandidate == null) {
        val (message, isError) = resolveBackupNotice(state.notice)
        SnackbarNoticeEffect(state.noticeId, message, isError, snackbarHostState, viewModel::clearNotice)
    }

    Scaffold(
        snackbarHost = { AppSnackbarHost(snackbarHostState) },
        topBar = {
            BlurredBar(backdrop) {
                AdaptiveTopAppBar(
                    title = stringResource(R.string.backup_restore),
                    color = barColor,
                    scrollBehavior = scrollBehavior,
                    navigationIcon = { BackIconButton(onClick = onBack) },
                    actions = {
                        AppBarButton(
                            onClick = { if (!state.isBusy) viewModel.refreshAll() },
                            enabled = !refreshing && !state.isBusy,
                        ) {
                            if (refreshing) InfiniteProgressIndicator(Modifier.size(20.dp))
                            else Icon(MiuixIcons.Symbol.Refresh.toImageVector(), stringResource(R.string.backup_refresh))
                        }
                    },
                )
            }
        },
    ) { padding ->
        Box(Modifier.fillMaxSize().then(if (backdrop != null) Modifier.layerBackdrop(backdrop) else Modifier)) {
            if (!state.hasLoadedConfig) {
                val message = state.configLoadError ?: stringResource(R.string.backup_read_failed)
                if (state.loadingConfig) {
                    ContentStatus(padding, message, loading = true)
                } else {
                    Column(
                        modifier = Modifier.fillMaxSize().padding(padding),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(8.dp, Alignment.CenterVertically),
                    ) {
                        ContentStatus(PaddingValues(0.dp), message, modifier = Modifier.height(IntrinsicSize.Min))
                        BackupRetryButton(enabled) { if (!state.isBusy) viewModel.refreshAll() }
                    }
                }
            } else {
                LazyColumn(
                    modifier = Modifier.fillMaxSize()
                        .scrollEndHaptic()
                        .appBarOverscroll(scrollBehavior)
                        .nestedScroll(scrollBehavior.nestedScrollConnection)
                        .padding(horizontal = 12.dp),
                    contentPadding = padding,
                    overscrollEffect = null,
                ) {
                    state.configLoadError?.let { error ->
                        item("backup_config_error") {
                            WarningCard(error, modifier = Modifier.fillMaxWidth().padding(top = 8.dp))
                        }
                    }
                    backupWebDavSection(state, enabled, showWebDavDialog, viewModel, onConfigure = configure@{
                        if (state.isBusy) return@configure
                        webDavSession += 1
                        viewModel.updateDraft { WebDavDraft.fromConfig(state.config) }
                        showWebDavDialog = true
                    })
                    groupedCardSection(
                        keyPrefix = "backup_local",
                        title = { stringResource(R.string.backup_section_local) },
                        items = listOf(
                            CardItem("export") {
                                BackupAction(
                                    title = stringResource(R.string.backup_export_local),
                                    summary = stringResource(R.string.backup_export_local_summary),
                                    enabled = enabled,
                                    inProgress = state.activeOperation == BackupOperation.EXPORTING_LOCAL,
                                    onClick = export@{
                                        if (state.isBusy) return@export
                                        if (state.selectedSections.isEmpty()) viewModel.exportLocal {}
                                        else runCatching {
                                            exportLauncher.launch(BackupFileStore.suggestedExportFilename())
                                        }.onFailure { scope.launch { snackbarHostState.showSnackbar(pickerError, withDismissAction = true) } }
                                    },
                                )
                            },
                            CardItem("import") {
                                BackupAction(
                                    title = stringResource(R.string.backup_import_local),
                                    summary = stringResource(R.string.backup_import_local_summary),
                                    enabled = enabled,
                                    inProgress = state.activeOperation == BackupOperation.PREVIEWING_LOCAL,
                                    onClick = openArchive@{
                                        if (state.isBusy) return@openArchive
                                        runCatching {
                                            importLauncher.launch(arrayOf("application/zip", "application/x-zip-compressed", "application/octet-stream"))
                                        }.onFailure { scope.launch { snackbarHostState.showSnackbar(pickerError, withDismissAction = true) } }
                                    },
                                )
                            },
                        ),
                    )
                    groupedCardSection(
                        keyPrefix = "backup_scope",
                        title = { stringResource(R.string.backup_section_scope) },
                        items = BackupSection.allOrdered.map { section ->
                            CardItem(section.wireName) {
                                CheckboxPreference(
                                    title = backupSectionTitle(section),
                                    summary = backupSectionSummary(section),
                                    checked = section in state.selectedSections,
                                    enabled = enabled,
                                    checkboxLocation = CheckboxLocation.End,
                                    onCheckedChange = { if (!state.isBusy) viewModel.toggleSection(section) },
                                )
                            }
                        },
                    )
                    item("backup_scope_note") {
                        BackupSupportingText(
                            stringResource(R.string.backup_scope_excluded_note),
                            Modifier.padding(start = 14.dp, top = 8.dp, end = 14.dp, bottom = 12.dp),
                        )
                    }
                }
            }
        }
    }

    WebDavConfigDialog(show = showWebDavDialog, sessionKey = webDavSession, state = state, viewModel = viewModel) {
        showWebDavDialog = false
    }

    // 业务状态清空后仍需保留弹窗内容，直到退场动画结束。
    var retainedRestore by remember { mutableStateOf<RestorePreviewState?>(null) }
    var retainedDelete by remember { mutableStateOf<RemoteSnapshot?>(null) }
    val latestRestore by rememberUpdatedState(state.restorePreview)
    val latestDelete by rememberUpdatedState(state.deleteCandidate)
    SideEffect {
        state.restorePreview?.let { retainedRestore = it }
        state.deleteCandidate?.let { retainedDelete = it }
    }
    (state.restorePreview ?: retainedRestore)?.let { restore ->
        RestorePreviewDialog(show = state.restorePreview != null, restore = restore, state = state, viewModel = viewModel) {
            if (latestRestore == null) retainedRestore = null
        }
    }
    (state.deleteCandidate ?: retainedDelete)?.let { snapshot ->
        DeleteSnapshotDialog(show = state.deleteCandidate != null, snapshot = snapshot, state = state, viewModel = viewModel) {
            if (latestDelete == null) retainedDelete = null
        }
    }
}

private fun LazyListScope.backupWebDavSection(
    state: BackupUiState,
    enabled: Boolean,
    showWebDavDialog: Boolean,
    viewModel: BackupViewModel,
    onConfigure: () -> Unit,
) {
    if (state.config.plaintextHttp) {
        item("backup_webdav_warning") {
            WarningCard(
                message = stringResource(R.string.backup_webdav_plaintext_warning),
                modifier = Modifier.fillMaxWidth().padding(top = 8.dp),
            )
        }
    }
    groupedCardSection(
        keyPrefix = "backup_webdav",
        title = { stringResource(R.string.backup_section_webdav) },
        items = buildList {
            add(CardItem("settings") {
                ArrowPreference(
                    title = stringResource(R.string.backup_webdav_settings),
                    summary = webDavSummary(state.config),
                    enabled = enabled,
                    onClick = onConfigure,
                )
            })
            add(CardItem("push") {
                BackupAction(
                    title = stringResource(R.string.backup_push_remote),
                    summary = stringResource(
                        R.string.backup_selected_scope_summary, state.selectedSections.size, BackupSection.allOrdered.size,
                    ),
                    enabled = enabled && state.config.configured,
                    inProgress = state.activeOperation == BackupOperation.PUSHING_REMOTE,
                    onClick = { if (!state.isBusy) viewModel.pushRemote() },
                )
            })
            if (state.config.configured) add(CardItem("test") {
                BackupAction(
                    stringResource(R.string.backup_test_saved), enabled = enabled,
                    inProgress = !showWebDavDialog && state.activeOperation == BackupOperation.TESTING_WEBDAV,
                    onClick = {
                        if (!state.isBusy) viewModel.testWebDavConnection(WebDavDraft.fromConfig(state.config))
                    },
                )
            })
        },
    )
    if (!state.config.configured) return
    val error = state.snapshotsError
    val hasSnapshots = state.snapshots.isNotEmpty()
    if (!hasSnapshots) {
        groupedCardSection("backup_snapshots", { stringResource(R.string.backup_section_snapshots) }, emptyList())
    }
    if (error != null || !hasSnapshots) {
        item("backup_snapshots_status") {
            AppContentCard(Modifier.fillMaxWidth()) {
                Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.CenterHorizontally) {
                    when {
                        error != null -> {
                            BackupInlineNotice(error, isError = true)
                            BackupRetryButton(enabled && !state.loadingSnapshots) {
                                if (!state.isBusy) viewModel.refreshSnapshots()
                            }
                        }
                        state.loadingSnapshots || !state.snapshotsLoaded -> InfiniteProgressIndicator(Modifier.size(20.dp))
                        else -> BackupSupportingText(stringResource(R.string.backup_snapshots_empty))
                    }
                }
            }
        }
    }
    if (hasSnapshots) {
        groupedCardSection(
            keyPrefix = "backup_snapshots",
            title = { stringResource(R.string.backup_section_snapshots) },
            items = state.snapshots.map { snapshot ->
                CardItem(snapshot.name) {
                    val timestamp = snapshot.createdAt.ifBlank { snapshot.modifiedAt }
                    val size = formatBytes(snapshot.size)
                    val previewing = state.activeOperation == BackupOperation.PREVIEWING_REMOTE &&
                        state.previewingSnapshot == snapshot.name
                    BasicComponent(
                        title = snapshot.name,
                        summary = if (timestamp.isBlank()) size else stringResource(
                            R.string.backup_snapshot_metadata, backupDate(timestamp), size,
                        ),
                        enabled = enabled,
                        onClick = { if (!state.isBusy) viewModel.previewRemote(snapshot) },
                        endActions = {
                            if (previewing) {
                                Box(Modifier.size(40.dp), contentAlignment = Alignment.Center) {
                                    InfiniteProgressIndicator(size = 18.dp)
                                }
                            } else {
                                IconButton(
                                    onClick = { if (!state.isBusy) viewModel.requestDeleteSnapshot(snapshot) },
                                    enabled = enabled,
                                ) {
                                    Icon(
                                        MiuixIcons.Symbol.Delete.toImageVector(),
                                        contentDescription = stringResource(R.string.common_delete),
                                        tint = MiuixTheme.colorScheme.onSurfaceVariantSummary,
                                    )
                                }
                            }
                        },
                    )
                }
            },
        )
        item("backup_snapshots_hint") {
            BackupSupportingText(
                stringResource(R.string.backup_snapshots_hint),
                Modifier.padding(start = 14.dp, top = 8.dp, end = 14.dp),
            )
        }
    }
}

@Composable
private fun BackupAction(title: String, enabled: Boolean, inProgress: Boolean, onClick: () -> Unit, summary: String? = null) {
    BasicComponent(
        title = title,
        summary = summary,
        enabled = enabled,
        onClick = onClick,
        endActions = { if (inProgress) InfiniteProgressIndicator(Modifier.size(20.dp)) },
    )
}

@Composable
private fun BackupRetryButton(enabled: Boolean, onClick: () -> Unit) {
    TextButton(
        text = stringResource(R.string.backup_retry),
        colors = ButtonDefaults.textButtonColorsPrimary(),
        enabled = enabled,
        onClick = onClick,
    )
}

@Composable
private fun webDavSummary(config: PublicWebDavConfig): String {
    if (!config.configured) return stringResource(R.string.backup_webdav_unconfigured)
    val address = if (config.directory.isBlank()) config.url else "${config.url.trimEnd('/')}/${config.directory}"
    val password = stringResource(if (config.hasPassword) R.string.backup_password_saved else R.string.backup_password_not_saved)
    return stringResource(R.string.backup_webdav_configured, address, password)
}

@Composable
internal fun BackupSupportingText(text: String, modifier: Modifier = Modifier) {
    Text(text, modifier = modifier, style = MiuixTheme.textStyles.body2, color = MiuixTheme.colorScheme.onSurfaceVariantSummary)
}

@Composable
internal fun backupDate(value: String): String {
    val locale = LocalLocale.current.platformLocale
    return runCatching {
        DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)
            .withLocale(locale).withZone(ZoneId.systemDefault()).format(Instant.parse(value))
    }.getOrDefault(value)
}

@Composable
internal fun backupSectionTitle(section: BackupSection): String = stringResource(when (section) {
    BackupSection.SINGBOX_CONFIG -> R.string.backup_scope_singbox
    BackupSection.RULES -> R.string.backup_scope_rules
    BackupSection.INBOUND -> R.string.backup_scope_inbound
    BackupSection.MODULE -> R.string.backup_scope_module
    BackupSection.CATALOG -> R.string.backup_scope_catalog
})

@Composable
private fun backupSectionSummary(section: BackupSection): String = stringResource(when (section) {
    BackupSection.SINGBOX_CONFIG -> R.string.backup_scope_singbox_summary
    BackupSection.RULES -> R.string.backup_scope_rules_summary
    BackupSection.INBOUND -> R.string.backup_scope_inbound_summary
    BackupSection.MODULE -> R.string.backup_scope_module_summary
    BackupSection.CATALOG -> R.string.backup_scope_catalog_summary
})

@Composable
internal fun resolveBackupNotice(notice: BackupNotice?): Pair<String, Boolean> = when (notice) {
    null -> "" to false
    BackupNotice.ConfigSaved -> stringResource(R.string.backup_notice_saved) to false
    BackupNotice.ConnectionSucceeded -> stringResource(R.string.backup_notice_connected) to false
    is BackupNotice.PushSucceeded -> {
        val result = notice.result
        val success = stringResource(R.string.backup_notice_pushed, result.filename)
        val pruned = if (result.pruned.isEmpty()) "" else stringResource(R.string.backup_notice_pruned, result.pruned.size)
        appendBackupWarnings(listOf(success, pruned), result.warnings) to false
    }
    BackupNotice.ExportSucceeded -> stringResource(R.string.backup_notice_exported) to false
    is BackupNotice.RestoreSucceeded -> {
        val result = notice.result
        val success = stringResource(R.string.backup_notice_restored, result.sections.size)
        val service = stringResource(when {
            result.restarted -> R.string.backup_notice_restarted
            result.wasRunning -> R.string.backup_notice_not_restarted
            else -> R.string.backup_notice_service_stopped
        })
        appendBackupWarnings(listOf(success, service), result.warnings) to false
    }
    is BackupNotice.SnapshotDeleted -> stringResource(R.string.backup_notice_deleted, notice.name) to false
    BackupNotice.SelectAtLeastOneSection -> stringResource(R.string.backup_error_select_section) to true
    BackupNotice.ArchiveTooLarge -> stringResource(R.string.backup_error_archive_size) to true
    BackupNotice.EmptyArchive -> stringResource(R.string.backup_error_empty_archive) to true
    is BackupNotice.ValidationError -> stringResource(when (notice.error) {
        WebDavValidationError.URL_REQUIRED -> R.string.backup_error_url_required
        WebDavValidationError.INVALID_URL -> R.string.backup_error_url
        WebDavValidationError.INVALID_DIRECTORY -> R.string.backup_error_directory
        WebDavValidationError.INVALID_CREDENTIALS -> R.string.backup_error_credentials
        WebDavValidationError.INVALID_MAX_SNAPSHOTS -> R.string.backup_error_max_snapshots
    }) to true
    is BackupNotice.CleanupUnconfirmed -> stringResource(R.string.backup_error_cleanup, notice.message) to true
    is BackupNotice.ApiError -> {
        val cause = notice.cause
        (if (cause.isNullOrBlank() || cause in notice.message) notice.message
        else stringResource(R.string.backup_error_with_cause, notice.message, cause)) to true
    }
}

@Composable
private fun appendBackupWarnings(parts: List<String>, warnings: List<String>): String {
    val warning = if (warnings.isEmpty()) "" else stringResource(R.string.backup_notice_warnings, warnings.joinToString("\n"))
    return (parts + warning).filter(String::isNotBlank).joinToString("\n")
}
