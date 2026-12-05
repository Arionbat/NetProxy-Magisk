package com.fanjv.netproxy.feature.backup.presentation

import com.fanjv.netproxy.core.api.ApiTestRequest
import com.fanjv.netproxy.core.api.ApiTestUploadRequest
import com.fanjv.netproxy.core.api.ModuleApiClient
import com.fanjv.netproxy.core.api.ModuleHttpResponse
import com.fanjv.netproxy.core.api.TestApiTransport
import com.fanjv.netproxy.core.api.apiSuccess
import com.fanjv.netproxy.feature.backup.data.BackupRepository
import com.fanjv.netproxy.feature.backup.data.LocalBackupArchive
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.MAX_BACKUP_UPLOAD_BYTES
import com.fanjv.netproxy.feature.backup.model.RemoteSnapshot
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import com.fanjv.netproxy.feature.backup.model.WebDavValidationError
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.job
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger

class BackupViewModelTest {
    @get:Rule val temporary = TemporaryFolder()

    private val url = "https://dav.example.com/dav"
    private val name = "netproxy-backup-20260709-010203.zip"
    private val newer = "netproxy-backup-20260709-020304.zip"
    private val zip = byteArrayOf(0x50, 0x4b, 0x03, 0x04)

    @Test fun initialLoadListsSnapshotsOnlyWhenWebDavIsConfigured() = runBlocking {
        val configured = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> config()
                "/backup/remote/list" -> list(name)
                else -> unexpected(it)
            }
        })
        configured.loadInitial()
        val loaded = configured.await { it.hasLoadedConfig && it.snapshotsLoaded && !it.loadingConfig }
        assertEquals(url, loaded.draft.url)
        assertEquals(listOf(name), loaded.snapshots.map { it.name })
        assertFalse(loaded.hasUnsavedDraftChanges)

        val unconfigured = model(this, TestApiTransport {
            assertEquals("/backup/config", it.path)
            config(configured = false)
        })
        unconfigured.loadInitial()
        val empty = unconfigured.await { it.hasLoadedConfig && !it.loadingConfig }
        assertFalse(empty.config.configured)
        assertFalse(empty.loadingSnapshots)
        assertFalse(empty.snapshotsLoaded)
        assertTrue(empty.snapshots.isEmpty())
    }

    @Test fun saveConfirmsServerConfigClearsPasswordAndReloadsSnapshotList() = runBlocking {
        val listings = AtomicInteger()
        val savedPatch = CompletableDeferred<ApiTestRequest>()
        val vm = model(this, TestApiTransport {
            when {
                it.method == "PUT" && it.path == "/backup/config" -> {
                    savedPatch.complete(it)
                    config(address = "$url/normalized", hasPassword = true)
                }
                it.path == "/backup/config" -> config()
                it.path == "/backup/remote/list" -> list(if (listings.incrementAndGet() == 1) name else newer)
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        vm.await { it.snapshotsLoaded && !it.loadingConfig }
        vm.setUrl("$url/normalized/")
        vm.setClearPassword(true)
        vm.setPasswordInput("fake-password")
        vm.saveWebDavConfig()
        val saved = vm.await { it.notice == BackupNotice.ConfigSaved && !it.isBusy && it.snapshots.singleOrNull()?.name == newer }
        val request = savedPatch.await()
        val patch = request.body.getValue("webdav").jsonObject
        assertTrue(request.mutation)
        assertEquals(JsonPrimitive("fake-password"), patch["password"])
        assertFalse("clear_password" in patch)
        assertTrue(saved.config.hasPassword)
        assertEquals("$url/normalized", saved.draft.url)
        assertTrue(saved.draft.passwordInput.isEmpty())
        assertFalse(saved.draft.clearPassword)
        assertFalse(saved.hasUnsavedDraftChanges)
    }

    @Test fun refreshAllPreservesUnsavedDraftAndClearsRemoteStateForDisabledConfig() = runBlocking {
        val configReads = AtomicInteger()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> if (configReads.incrementAndGet() == 1) config() else config(configured = false)
                "/backup/remote/list" -> list(name)
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        vm.await { it.snapshotsLoaded && !it.loadingConfig }
        vm.setPasswordInput("fake-draft")
        vm.refreshAll()
        val refreshed = vm.await { !it.loadingConfig && !it.config.configured }
        assertEquals("fake-draft", refreshed.draft.passwordInput)
        assertTrue(refreshed.hasUnsavedDraftChanges)
        assertTrue(refreshed.snapshots.isEmpty())
        assertFalse(refreshed.snapshotsLoaded)
        assertFalse(refreshed.loadingSnapshots)
    }

    @Test fun testsCurrentDraftWithoutSavingAndRejectsAnEmptyUrl() = runBlocking {
        val tested = CompletableDeferred<ApiTestRequest>()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> config(configured = false)
                "/backup/test" -> { tested.complete(it); config(address = "$url/server") }
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        vm.await { it.hasLoadedConfig }
        vm.testWebDavConnection()
        val validation = vm.state.value
        assertEquals(BackupNotice.ValidationError(WebDavValidationError.URL_REQUIRED), validation.notice)
        assertFalse(tested.isCompleted)
        vm.setUrl(url)
        vm.setDirectory("a/./b")
        vm.setPasswordInput("fake-test")
        vm.testWebDavConnection()
        val result = vm.await { it.notice == BackupNotice.ConnectionSucceeded && !it.isBusy }
        assertTrue(result.noticeId > validation.noticeId)
        assertFalse(result.config.configured)
        assertEquals(url, result.draft.url)
        assertEquals("fake-test", result.draft.passwordInput)
        val request = tested.await()
        assertFalse(request.mutation)
        val patch = request.body.getValue("webdav").jsonObject
        assertEquals(JsonPrimitive("fake-test"), patch["password"])
        assertEquals(JsonPrimitive("a/b"), patch["directory"])
        vm.clearNotice()
        assertNull(vm.state.value.notice)
        assertEquals(result.noticeId, vm.state.value.noticeId)
    }

    @Test fun testAndSaveValidateAndSubmitExplicitDraftsWithoutSetters() = runBlocking {
        val requests = mutableListOf<ApiTestRequest>()
        val testedDraft = WebDavDraft(url = "$url/test", passwordInput = "fake-test")
        val savedDraft = WebDavDraft(url = "$url/save", passwordInput = "fake-save")
        val vm = model(this, TestApiTransport {
            when (it.method to it.path) {
                "POST" to "/backup/test", "PUT" to "/backup/config" -> {
                    requests += it
                    config(address = savedDraft.url, hasPassword = true)
                }
                "GET" to "/backup/remote/list" -> list(name)
                else -> unexpected(it)
            }
        })

        vm.testWebDavConnection(testedDraft.copy(url = ""))
        assertEquals(BackupNotice.ValidationError(WebDavValidationError.URL_REQUIRED), vm.state.value.notice)
        vm.saveWebDavConfig(savedDraft.copy(maxSnapshotsText = "11"))
        assertEquals(BackupNotice.ValidationError(WebDavValidationError.INVALID_MAX_SNAPSHOTS), vm.state.value.notice)
        assertTrue(requests.isEmpty())

        vm.testWebDavConnection(testedDraft)
        vm.await { it.notice == BackupNotice.ConnectionSucceeded && !it.isBusy }
        vm.saveWebDavConfig(savedDraft)
        val saved = vm.await { it.notice == BackupNotice.ConfigSaved && !it.isBusy }
        assertEquals(listOf("/backup/test", "/backup/config"), requests.map { it.path })
        assertEquals(listOf(testedDraft.toPatchJson(), savedDraft.toPatchJson()), requests.map { it.body })
        assertEquals(savedDraft.url, saved.config.url)
        assertTrue(saved.draft.passwordInput.isEmpty())
    }

    @Test fun pushUsesChosenSectionsAndRefreshesSnapshotList() = runBlocking {
        val listings = AtomicInteger()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> config()
                "/backup/remote/list" -> list(if (listings.incrementAndGet() == 1) name else newer)
                "/backup/remote/push" -> {
                    assertEquals("[\"rules\"]", it.body.getValue("sections").toString())
                    apiSuccess("""{"filename":"$newer"}""")
                }
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        vm.await { it.snapshotsLoaded }
        BackupSection.allOrdered.filterNot { it == BackupSection.RULES }.forEach(vm::toggleSection)
        vm.pushRemote()
        val state = vm.await { it.notice is BackupNotice.PushSucceeded && it.snapshots.singleOrNull()?.name == newer }
        assertEquals(newer, (state.notice as BackupNotice.PushSucceeded).result.filename)
        vm.await { !it.isBusy }
        vm.toggleSection(BackupSection.RULES)
        vm.pushRemote()
        assertEquals(BackupNotice.SelectAtLeastOneSection, vm.state.value.notice)
        assertEquals(2, listings.get())
    }

    @Test fun exportCleansFileOnSuccessFailureAndCancellation() = runBlocking {
        val directory = temporary.newFolder()
        val vm = model(this, object : TestApiTransport() {
            override suspend fun respond(request: ApiTestRequest) = unexpected(request)
            override suspend fun download(path: String, query: Map<String, String>, destination: File, expectedContentType: String) {
                destination.writeBytes(zip)
            }
        }, directory)
        vm.exportLocal { assertArrayEquals(zip, it.readBytes()) }
        vm.await { it.notice == BackupNotice.ExportSucceeded && !it.isBusy }
        assertTrue(directory.listFiles().orEmpty().isEmpty())
        vm.exportLocal {
            assertTrue(it.isFile)
            throw IOException("模拟写入失败")
        }
        val rejected = vm.await { it.notice is BackupNotice.ApiError && !it.isBusy }
        assertEquals(BackupNotice.ApiError(null, "模拟写入失败"), rejected.notice)
        assertTrue(directory.listFiles().orEmpty().isEmpty())
        val delivered = CompletableDeferred<File>()
        vm.exportLocal {
            delivered.complete(it)
            awaitCancellation()
        }
        val file = withTimeout(5_000) { delivered.await() }
        assertTrue(file.isFile)
        coroutineContext.job.children.single().cancelAndJoin()
        assertFalse(file.exists())
        assertFalse(vm.state.value.isBusy)
        assertEquals(rejected.noticeId, vm.state.value.noticeId)
    }

    @Test fun localPreviewReportsEmptyAndTooLargeBeforeUpload() = runBlocking {
        val vm = model(this, TestApiTransport { unexpected(it) })
        vm.previewLocal({ ByteArray(MAX_BACKUP_UPLOAD_BYTES + 1) })
        assertEquals(BackupNotice.ArchiveTooLarge, vm.state.value.notice)
        vm.previewLocal({ byteArrayOf() })
        assertEquals(BackupNotice.EmptyArchive, vm.state.value.notice)
        assertNull(vm.state.value.restorePreview)
        assertFalse(vm.state.value.isBusy)
    }

    @Test fun localArchivePreviewPassesBytesAndDisplayNameFromTheReader() = runBlocking {
        val archive = LocalBackupArchive(zip, "archive-from-picker.zip")
        val vm = model(this, object : TestApiTransport() {
            override suspend fun respond(request: ApiTestRequest) = unexpected(request)

            override suspend fun respondUpload(request: ApiTestUploadRequest): ModuleHttpResponse {
                assertEquals("/backup/preview", request.path)
                assertArrayEquals(archive.bytes, request.body)
                return preview()
            }
        })
        val releaseArchive = CompletableDeferred<Unit>()
        vm.previewLocalArchive {
            releaseArchive.await()
            archive
        }
        try {
            assertEquals(BackupOperation.PREVIEWING_LOCAL, vm.state.value.activeOperation)
            assertNull(vm.state.value.previewingSnapshot)
        } finally {
            releaseArchive.complete(Unit)
        }
        val state = vm.await { it.restorePreview != null && !it.isBusy }
        val source = state.restorePreview?.source as RestoreSource.Local
        assertArrayEquals(zip, source.bytes)
        assertEquals("archive-from-picker.zip", source.displayName)
    }

    @Test fun remotePreviewTracksOnlyTheRequestedSnapshotUntilSuccessOrError() = runBlocking {
        for (fails in listOf(false, true)) {
            val release = CompletableDeferred<Unit>()
            val vm = model(this, TestApiTransport { request ->
                assertEquals("/backup/preview", request.path)
                assertEquals(JsonPrimitive(name), request.body["remote"])
                release.await()
                if (fails) apiError(422, "backup.validation_failed", "归档校验失败", "{}") else preview()
            })
            vm.previewRemote(RemoteSnapshot(name))
            try {
                val inFlight = vm.state.value
                assertEquals(BackupOperation.PREVIEWING_REMOTE, inFlight.activeOperation)
                assertEquals(name, inFlight.previewingSnapshot)
                vm.previewRemote(RemoteSnapshot(newer))
                assertEquals(name, vm.state.value.previewingSnapshot)
            } finally {
                release.complete(Unit)
            }

            val completed = vm.await { !it.isBusy }
            assertNull(completed.previewingSnapshot)
            if (fails) {
                assertEquals(BackupNotice.ApiError("backup.validation_failed", "归档校验失败"), completed.notice)
                assertNull(completed.restorePreview)
            } else {
                assertNull(completed.notice)
                assertEquals(RestoreSource.Remote(name), completed.restorePreview?.source)
            }
        }
    }

    @Test fun localAndRemotePreviewRestoreOnlyTheSelectedAvailableSections() = runBlocking {
        val restoreRelease = CompletableDeferred<Unit>()
        val localRestore = CompletableDeferred<ApiTestUploadRequest>()
        val vm = model(this, object : TestApiTransport() {
            override suspend fun respond(request: ApiTestRequest): ModuleHttpResponse = when (request.path) {
                "/backup/preview" -> {
                    assertEquals(JsonPrimitive(name), request.body["remote"])
                    preview()
                }
                "/backup/remote/pull" -> {
                    assertEquals(JsonPrimitive(name), request.body["name"])
                    assertEquals("[\"rules\"]", request.body["sections"].toString())
                    restored("rules")
                }
                else -> unexpected(request)
            }

            override suspend fun respondUpload(request: ApiTestUploadRequest): ModuleHttpResponse = when (request.path) {
                "/backup/preview" -> { assertArrayEquals(zip, request.body); preview() }
                "/backup/import" -> {
                    localRestore.complete(request)
                    restoreRelease.await()
                    restored("catalog")
                }
                else -> error("非预期请求：${request.path}")
            }
        })
        vm.previewLocal({ zip }, "fixture.zip")
        val local = vm.await { it.restorePreview != null && !it.isBusy }.restorePreview!!
        assertEquals(RestoreSource.Local(zip.copyOf(), "fixture.zip"), local.source)
        assertEquals(RestoreSource.Local(zip, "fixture.zip").hashCode(), local.source.hashCode())
        assertEquals(listOf(BackupSection.RULES, BackupSection.CATALOG), local.availableSections)
        vm.toggleRestoreSection(BackupSection.INBOUND)
        vm.toggleRestoreSection(BackupSection.RULES)
        vm.toggleRestoreSection(BackupSection.CATALOG)
        vm.confirmRestore()
        assertEquals(BackupNotice.SelectAtLeastOneSection, vm.state.value.notice)
        vm.toggleRestoreSection(BackupSection.CATALOG)
        vm.confirmRestore()
        try {
            val request = withTimeout(5_000) { localRestore.await() }
            vm.dismissRestorePreview()
            vm.toggleRestoreSection(BackupSection.RULES)
            assertEquals(setOf(BackupSection.CATALOG), vm.state.value.restorePreview?.selectedSections)
            assertEquals(mapOf("sections" to "catalog"), request.query)
            assertArrayEquals(zip, request.body)
        } finally {
            restoreRelease.complete(Unit)
        }
        val imported = vm.await { it.notice is BackupNotice.RestoreSucceeded && !it.isBusy }
        assertNull(imported.restorePreview)
        assertEquals(listOf("catalog"), (imported.notice as BackupNotice.RestoreSucceeded).result.sections)

        vm.previewRemote(RemoteSnapshot(name))
        val remote = vm.await { it.restorePreview != null && !it.isBusy }
        assertEquals(RestoreSource.Remote(name), remote.restorePreview?.source)
        vm.toggleRestoreSection(BackupSection.CATALOG)
        vm.confirmRestore()
        val pulled = vm.await { it.notice is BackupNotice.RestoreSucceeded && it.noticeId > imported.noticeId && !it.isBusy }
        assertNull(pulled.restorePreview)
        assertEquals(listOf("rules"), (pulled.notice as BackupNotice.RestoreSucceeded).result.sections)
    }

    @Test fun restoreErrorsPreservePreviewMapCauseAndExposeUnconfirmedCleanup() = runBlocking {
        val pulls = AtomicInteger()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/preview" -> preview()
                "/backup/remote/pull" -> if (pulls.incrementAndGet() == 1) {
                    apiError(422, "backup.validation_failed", "候选配置不通过", """{"cause":"规则无效"}""")
                } else apiError(500, "backup.cleanup_unconfirmed", "请重启设备", """{"was_running":true}""")
                else -> unexpected(it)
            }
        })
        vm.previewRemote(RemoteSnapshot(name))
        val preview = vm.await { it.restorePreview != null && !it.isBusy }.restorePreview
        vm.confirmRestore()
        val failure = vm.await { it.notice is BackupNotice.ApiError && !it.isBusy }
        assertEquals(BackupNotice.ApiError("backup.validation_failed", "候选配置不通过", "规则无效"), failure.notice)
        assertEquals(preview, failure.restorePreview)
        vm.confirmRestore()
        val cleanup = vm.await { it.notice is BackupNotice.CleanupUnconfirmed && !it.isBusy }
        assertEquals(BackupNotice.CleanupUnconfirmed("请重启设备"), cleanup.notice)
        assertTrue(cleanup.noticeId > failure.noticeId)
        assertEquals(2, pulls.get())
    }

    @Test fun deleteRequiresConfirmationAndKeepsItVisibleUntilRequestFinishes() = runBlocking {
        val entered = CompletableDeferred<Unit>()
        val release = CompletableDeferred<Unit>()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> config()
                "/backup/remote/list" -> list(name)
                "/backup/remote/$name" -> {
                    assertEquals("DELETE", it.method)
                    entered.complete(Unit)
                    release.await()
                    apiSuccess("{}")
                }
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        val snapshot = vm.await { it.snapshotsLoaded }.snapshots.single()
        vm.confirmDeleteSnapshot()
        assertFalse(entered.isCompleted)
        vm.requestDeleteSnapshot(snapshot)
        vm.dismissDeleteSnapshot()
        assertNull(vm.state.value.deleteCandidate)
        vm.requestDeleteSnapshot(snapshot)
        vm.confirmDeleteSnapshot()
        try {
            withTimeout(5_000) { entered.await() }
            vm.dismissDeleteSnapshot()
            assertEquals(snapshot, vm.state.value.deleteCandidate)
        } finally {
            release.complete(Unit)
        }
        val done = vm.await { it.notice is BackupNotice.SnapshotDeleted && !it.isBusy }
        assertNull(done.deleteCandidate)
        assertTrue(done.snapshots.isEmpty())
        assertEquals(BackupNotice.SnapshotDeleted(name), done.notice)
    }

    @Test fun activeOperationRejectsDuplicateAndDifferentOperations() = runBlocking {
        val entered = CompletableDeferred<Unit>()
        val release = CompletableDeferred<Unit>()
        val calls = AtomicInteger()
        val vm = model(this, TestApiTransport {
            assertEquals("/backup/test", it.path)
            calls.incrementAndGet()
            entered.complete(Unit)
            release.await()
            config()
        })
        vm.setUrl(url)
        vm.testWebDavConnection()
        try {
            withTimeout(5_000) { entered.await() }
            assertEquals(BackupOperation.TESTING_WEBDAV, vm.state.value.activeOperation)
            vm.testWebDavConnection()
            vm.pushRemote()
            vm.previewLocal({ error("忙碌时不得读取文件") })
        } finally {
            release.complete(Unit)
        }
        vm.await { !it.isBusy }
        assertEquals(1, calls.get())
        assertEquals(BackupNotice.ConnectionSucceeded, vm.state.value.notice)
    }

    @Test fun latestSnapshotRefreshWinsAndFailureRetainsTheDisplayedList() = runBlocking {
        val calls = AtomicInteger()
        val staleEntered = CompletableDeferred<Unit>()
        val staleRelease = CompletableDeferred<Unit>()
        val vm = model(this, TestApiTransport {
            when (it.path) {
                "/backup/config" -> config()
                "/backup/remote/list" -> when (calls.incrementAndGet()) {
                    1 -> list(name)
                    2 -> { staleEntered.complete(Unit); staleRelease.await(); list(name) }
                    3 -> list(newer)
                    else -> apiError(502, "backup.webdav_failed", "模拟连接失败", "{}")
                }
                else -> unexpected(it)
            }
        })
        vm.loadInitial()
        vm.await { it.snapshotsLoaded && !it.loadingSnapshots }
        vm.refreshSnapshots()
        try {
            withTimeout(5_000) { staleEntered.await() }
            assertTrue(vm.state.value.snapshotsLoaded)
            assertEquals(name, vm.state.value.snapshots.single().name)
            vm.refreshSnapshots()
            vm.await { it.snapshots.singleOrNull()?.name == newer && !it.loadingSnapshots }
        } finally {
            staleRelease.complete(Unit)
        }
        val pendingRefreshes = coroutineContext.job.children.toList()
        withTimeout(5_000) { pendingRefreshes.joinAll() }
        assertEquals(newer, vm.state.value.snapshots.single().name)
        vm.refreshSnapshots()
        val failure = vm.await { it.snapshotsError != null && !it.loadingSnapshots }
        assertTrue(failure.snapshotsLoaded)
        assertEquals(newer, failure.snapshots.single().name)
        assertEquals("模拟连接失败", failure.snapshotsError)
    }

    private fun model(scope: CoroutineScope, transport: TestApiTransport, directory: File = temporary.newFolder()): BackupViewModel =
        BackupViewModel(BackupRepository(ModuleApiClient(transport), directory), scope)

    private suspend fun BackupViewModel.await(check: (BackupUiState) -> Boolean): BackupUiState =
        withTimeout(5_000) { state.first { check(it) } }

    private fun config(configured: Boolean = true, address: String = url, hasPassword: Boolean = false) =
        apiSuccess("""{"webdav":{"url":"${if (configured) address else ""}","configured":$configured,"has_password":$hasPassword}}""")

    private fun list(name: String) = apiSuccess("""{"snapshots":[{"name":"$name"}]}""")

    private fun preview() = apiSuccess("""{"manifest":{"sections":["catalog","future","rules"]},"files":2}""")

    private fun restored(section: String) = apiSuccess("""{"sections":["$section"],"was_running":true,"restarted":true}""")

    private fun apiError(status: Int, code: String, message: String, data: String) =
        ModuleHttpResponse(status, """{"schema":1,"ok":false,"code":"$code","message":"$message","data":$data}""")

    private fun unexpected(request: ApiTestRequest): Nothing = error("非预期请求：${request.method} ${request.path}")
}
