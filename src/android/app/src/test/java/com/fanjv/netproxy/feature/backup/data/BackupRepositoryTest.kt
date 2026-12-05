package com.fanjv.netproxy.feature.backup.data

import com.fanjv.netproxy.core.api.ApiTestRequest
import com.fanjv.netproxy.core.api.ApiTestUploadRequest
import com.fanjv.netproxy.core.api.ModuleApiClient
import com.fanjv.netproxy.core.api.TestApiTransport
import com.fanjv.netproxy.core.api.apiSuccess
import com.fanjv.netproxy.feature.backup.model.BackupArchiveTooLargeException
import com.fanjv.netproxy.feature.backup.model.BackupEmptyFileException
import com.fanjv.netproxy.feature.backup.model.BackupSection
import com.fanjv.netproxy.feature.backup.model.MAX_BACKUP_UPLOAD_BYTES
import com.fanjv.netproxy.feature.backup.model.WebDavDraft
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.io.IOException

class BackupRepositoryTest {
    @get:Rule val temporary = TemporaryFolder()

    private val name = "netproxy-backup-20260709-010203.zip"
    private val sections = listOf(BackupSection.CATALOG, BackupSection.RULES, BackupSection.CATALOG)
    private val zip = byteArrayOf(0x50, 0x4b, 0x03, 0x04, 0, -1)
    private val sectionQuery = mapOf("sections" to "rules,catalog")

    @Test fun configReadSaveAndTestUseExpectedMethodsAndDoNotPersistConnectionTest() = runBlocking {
        val requests = mutableListOf<ApiTestRequest>()
        val repository = repo(TestApiTransport {
            requests += it
            apiSuccess("""{"webdav":{"url":"https://dav.example.com","has_password":true,"max_snapshots":3}}""")
        })
        val patch = WebDavDraft(url = "https://dav.example.com", passwordInput = "fake-password").toPatchJson()
        assertTrue(repository.readConfig().hasPassword)
        assertEquals(3, repository.saveConfig(patch).maxSnapshots)
        assertEquals("https://dav.example.com", repository.testWebDav(patch).url)
        assertTrue(repository.testWebDav().hasPassword)
        assertEquals(listOf(
            req("GET", "/backup/config"),
            req("PUT", "/backup/config", patch.toString(), mutation = true),
            req("POST", "/backup/test", patch.toString()),
            req("POST", "/backup/test"),
        ), requests)
    }

    @Test fun localPreviewAndImportSendRawBytesWithDifferentCancellationPolicies() = runBlocking {
        val requests = mutableListOf<ApiTestUploadRequest>()
        val repository = repo(object : TestApiTransport() {
            override suspend fun respond(request: ApiTestRequest) = error("不应发送 JSON 请求")
            override suspend fun respondUpload(request: ApiTestUploadRequest) = if (request.mutation) {
                requests += request
                apiSuccess("""{"sections":["rules","catalog"],"was_running":true,"restarted":true,"rolled_back":false}""")
            } else {
                requests += request
                apiSuccess("""{"files":2,"manifest":{"sections":["catalog","rules"]}}""")
            }
        })
        assertEquals(2, repository.previewLocal(zip).files)
        val restored = repository.importLocal(zip, sections)
        assertTrue(restored.wasRunning)
        assertTrue(restored.restarted)
        assertEquals(listOf("rules", "catalog"), restored.sections)
        assertEquals(2, requests.size)
        for (request in requests) {
            assertEquals("POST", request.method)
            assertEquals("application/zip", request.mediaType)
            assertArrayEquals(zip, request.body)
        }
        assertEquals("/backup/preview", requests[0].path)
        assertEquals(emptyMap<String, String>(), requests[0].query)
        assertFalse(requests[0].mutation)
        assertEquals("/backup/import", requests[1].path)
        assertEquals(sectionQuery, requests[1].query)
        assertTrue(requests[1].mutation)
    }

    @Test fun remotePreviewPushListPullAndDeleteMatchWireContract() = runBlocking {
        val requests = mutableListOf<ApiTestRequest>()
        val repository = repo(TestApiTransport {
            requests += it
            when (it.path) {
                "/backup/preview" -> apiSuccess("""{"files":4,"size":4294967296}""")
                "/backup/remote/push" -> apiSuccess("""{"filename":"$name","warnings":["测试提醒"]}""")
                "/backup/remote/list" -> apiSuccess("""{"snapshots":[{"name":"$name","size":4294967296,"modified_at":"2026-07-09T01:02:03Z"}]}""")
                "/backup/remote/pull" -> apiSuccess("""{"restarted":true,"manifest":{"sections":["rules"]}}""")
                "/backup/remote/$name" -> apiSuccess("""{"name":"$name"}""")
                else -> error("非预期路径：${it.path}")
            }
        })
        assertEquals(4_294_967_296L, repository.previewRemote(name).size)
        val push = repository.pushRemote(sections)
        assertEquals(name, push.filename)
        assertEquals(listOf("测试提醒"), push.warnings)
        val snapshot = repository.listRemote().single()
        assertEquals(name, snapshot.name)
        assertEquals(4_294_967_296L, snapshot.size)
        assertEquals("2026-07-09T01:02:03Z", snapshot.modifiedAt)
        assertTrue(repository.pullRemote(name, sections).restarted)
        repository.deleteRemote(name)
        assertEquals(listOf(
            req("POST", "/backup/preview", """{"remote":"$name"}"""),
            req("POST", "/backup/remote/push", """{"sections":["rules","catalog"]}""", mutation = true),
            req("GET", "/backup/remote/list"),
            req("POST", "/backup/remote/pull", """{"name":"$name","sections":["rules","catalog"]}""", mutation = true),
            req("DELETE", "/backup/remote/$name", mutation = true),
        ), requests)
    }

    @Test fun exportUsesZipMimeAndPrunesOnlyExpiredBackupFiles() = runBlocking {
        val directory = temporary.newFolder()
        val oldTime = System.currentTimeMillis() - 26 * 60 * 60 * 1000L
        fun create(name: String, old: Boolean): File = File(directory, name).apply {
            writeText("fixture")
            if (old) assertTrue(setLastModified(oldTime))
        }
        val stale = create(name, old = true)
        val staleTemp = create("netproxy-backup-1234.zip", old = true)
        val otherZip = create("other.zip", old = true)
        val otherExtension = create("netproxy-backup-1234.txt", old = true)
        val fresh = create("netproxy-backup-2345.zip", old = false)
        val target = repo(downloadTransport { destination -> destination.writeBytes(zip) }, directory).exportToTempFile(sections)
        assertEquals(directory, target.parentFile)
        assertTrue(target.name.startsWith("netproxy-backup-"))
        assertTrue(target.name.endsWith(".zip"))
        assertArrayEquals(zip, target.readBytes())
        assertFalse(stale.exists())
        assertFalse(staleTemp.exists())
        assertTrue(otherZip.exists())
        assertTrue(otherExtension.exists())
        assertTrue(fresh.exists())
    }

    @Test fun emptyFailedAndCancelledExportsLeaveNoTemporaryFile() = runBlocking {
        val directory = temporary.newFolder()
        val failure = IOException("测试下载失败")
        val empty = repo(downloadTransport {}, directory)
        assertTrue(
            "导出空文件应抛出 IOException",
            runCatching { empty.exportToTempFile(sections) }.exceptionOrNull() is IOException,
        )
        assertEquals("导出空文件后不应残留临时文件", emptyList<File>(), directory.listFiles().orEmpty().toList())

        val broken = repo(downloadTransport { it.writeBytes(zip); throw failure }, directory)
        val brokenError = runCatching { broken.exportToTempFile(sections) }.exceptionOrNull()
        assertTrue(
            "下载失败应抛出对应的 IOException（含协程栈恢复克隆实例），实际为：${brokenError?.javaClass?.name}:${brokenError?.message}",
            brokenError is IOException &&
                (brokenError === failure || brokenError.cause === failure || brokenError.message == failure.message),
        )
        assertEquals("下载失败后不应残留临时文件", emptyList<File>(), directory.listFiles().orEmpty().toList())

        repeat(5) { attempt ->
            val started = CompletableDeferred<File>()
            val cancelled = repo(downloadTransport { it.writeBytes(zip); started.complete(it); awaitCancellation() }, directory)
            withTimeout(5_000) {
                val download = launch { cancelled.exportToTempFile(sections) }
                val target = started.await()
                assertTrue("尝试 $attempt：取消前应已创建临时文件", target.isFile)
                download.cancelAndJoin()
                assertFalse("尝试 $attempt：取消后应删除临时文件", target.exists())
            }
            assertEquals(
                "尝试 $attempt：取消后导出目录不应残留文件",
                emptyList<File>(),
                directory.listFiles().orEmpty().toList(),
            )
        }
    }

    @Test fun uploadLimitAcceptsExactlyFourMiBAndInvalidInputsNeverReachApi() = runBlocking {
        var uploads = 0
        val repository = repo(object : TestApiTransport() {
            override suspend fun respond(request: ApiTestRequest) = error("无效输入不应发送到 API")
            override suspend fun respondUpload(request: ApiTestUploadRequest) = apiSuccess("{}").also {
                assertEquals(MAX_BACKUP_UPLOAD_BYTES, request.body.size)
                uploads++
            }
        })
        val empty = byteArrayOf()
        val large = ByteArray(MAX_BACKUP_UPLOAD_BYTES + 1)
        val exact = ByteArray(MAX_BACKUP_UPLOAD_BYTES)
        assertTrue(runCatching { repository.previewLocal(empty) }.exceptionOrNull() is BackupEmptyFileException)
        assertTrue(runCatching { repository.importLocal(empty, sections) }.exceptionOrNull() is BackupEmptyFileException)
        assertTrue(runCatching { repository.previewLocal(large) }.exceptionOrNull() is BackupArchiveTooLargeException)
        assertTrue(runCatching { repository.importLocal(large, sections) }.exceptionOrNull() is BackupArchiveTooLargeException)
        for (invalid in listOf("", "../$name", "$name?x", "test.zip")) {
            assertTrue(runCatching { repository.previewRemote(invalid) }.exceptionOrNull() is IllegalArgumentException)
            assertTrue(runCatching { repository.pullRemote(invalid, sections) }.exceptionOrNull() is IllegalArgumentException)
            assertTrue(runCatching { repository.deleteRemote(invalid) }.exceptionOrNull() is IllegalArgumentException)
        }
        assertTrue(runCatching { repository.exportToTempFile(emptyList()) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { repository.importLocal(zip, emptyList()) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { repository.pushRemote(emptyList()) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { repository.pullRemote(name, emptyList()) }.exceptionOrNull() is IllegalArgumentException)
        assertEquals(0, uploads)
        repository.previewLocal(exact)
        repository.importLocal(exact, sections)
        assertEquals(2, uploads)
    }

    private fun req(method: String, path: String, body: String = "{}", mutation: Boolean = false) =
        ApiTestRequest(method, path, Json.parseToJsonElement(body).jsonObject, emptyMap(), mutation)

    private fun repo(transport: TestApiTransport, directory: File = temporary.newFolder()) =
        BackupRepository(ModuleApiClient(transport), directory)

    private fun downloadTransport(write: suspend (File) -> Unit) = object : TestApiTransport() {
        override suspend fun respond(request: ApiTestRequest) = error("导出不应发送 JSON 请求")
        override suspend fun download(path: String, query: Map<String, String>, destination: File, expectedContentType: String) {
            assertEquals("/backup/export", path)
            assertEquals(sectionQuery, query)
            assertEquals("application/zip", expectedContentType)
            write(destination)
        }
    }
}
