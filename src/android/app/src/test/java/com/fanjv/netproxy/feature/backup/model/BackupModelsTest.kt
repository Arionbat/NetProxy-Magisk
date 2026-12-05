package com.fanjv.netproxy.feature.backup.model

import com.fanjv.netproxy.feature.backup.data.BackupFileStore
import com.fanjv.netproxy.feature.backup.data.LocalBackupArchive
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.job
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.*
import org.junit.Test
import java.io.InputStream
import java.time.Instant

class BackupModelsTest {
    @Test fun sectionsNormalizeInWireOrderAndUnknownSectionsDoNotGetSelected() {
        assertEquals(listOf("singbox_config", "rules", "inbound", "module", "catalog"), BackupSection.allOrdered.map { it.wireName })
        val normalized = BackupSection.normalize(listOf(BackupSection.CATALOG, BackupSection.RULES, BackupSection.CATALOG))
        assertEquals(listOf(BackupSection.RULES, BackupSection.CATALOG), normalized)
        assertEquals(normalized, BackupManifest(sections = listOf("catalog", "future", "rules", "rules")).parsedSections)
        assertNull(BackupSection.fromWireName("RULES"))
        assertEquals(WebDavProxyMode.AUTO, WebDavProxyMode.fromWireName("future"))
    }

    @Test fun snapshotNameRequiresAnExactUnescapedSinglePathSegment() {
        val name = "netproxy-backup-20260709-000102.zip"
        assertTrue(isValidSnapshotFilename(name))
        for (invalid in listOf("", "../$name", "$name/other", "$name?x", "%2f$name", "$name\n", name.uppercase(),
            "netproxy-backup-260709-000102.zip", "netproxy-backup-20260709-000102.zip.bak", "junk-$name")) {
            assertFalse(invalid, isValidSnapshotFilename(invalid))
        }
    }

    @Test fun validatesWebDavAddressAndNormalizesSlashesLikeModule() {
        assertNull(WebDavDraft(url = "  ").validate())
        assertEquals(WebDavValidationError.URL_REQUIRED, WebDavDraft().validate(requireUrl = true))
        val draft = WebDavDraft(url = "  HTTP://dav.example.com:8080/dav///  ", directory = "/a//./b/")
        assertNull(draft.validate(requireUrl = true))
        assertTrue(draft.isPlaintextHttp)
        assertEquals("HTTP://dav.example.com:8080/dav", draft.normalizedUrl())
        assertEquals("https://dav.example.com/", WebDavDraft(url = "https://dav.example.com///").normalizedUrl())
        assertEquals("https://dav.example.com", WebDavDraft(url = "https://dav.example.com").normalizedUrl())
        assertEquals("a/b", draft.normalizedDirectory())
        assertNull(WebDavDraft(url = "https://[::1]:8080/dav").validate())
        for (url in listOf("ftp://dav.example.com", "https:///no-host", "https://fake-user@dav.example.com",
            "https://dav.example.com?", "https://dav.example.com/#", "https://dav.example.com/a\\z",
            "https://dav.example.com/a\u0000z", "https://dav.example.com/%0a", "https://[bad/dav")) {
            assertEquals(url, WebDavValidationError.INVALID_URL, WebDavDraft(url = url).validate())
        }
    }

    @Test fun validatesDirectoryCredentialsAndSnapshotRetentionEvenWithNoUrl() {
        for (directory in listOf("../a", "a/../b", "a\\b", "a/\u0000/b")) {
            assertEquals(WebDavValidationError.INVALID_DIRECTORY, WebDavDraft(directory = directory).validate())
        }
        for (character in listOf('\r', '\n', '\u0000')) {
            assertEquals(WebDavValidationError.INVALID_CREDENTIALS, WebDavDraft(username = "x$character").validate())
            assertEquals(WebDavValidationError.INVALID_CREDENTIALS, WebDavDraft(passwordInput = "x$character").validate())
        }
        for (invalid in listOf("invalid", "-1", "101", "99999999999", "1.5")) {
            assertEquals(WebDavValidationError.INVALID_MAX_SNAPSHOTS, WebDavDraft(maxSnapshotsText = invalid).validate())
        }
        assertEquals(0, WebDavDraft(maxSnapshotsText = "  ").parseMaxSnapshots())
        assertEquals(100, WebDavDraft(maxSnapshotsText = " 100 ").parseMaxSnapshots())
    }

    @Test fun webDavPatchOmitsNullAndDistinguishesKeepSetAndClearPassword() {
        val base = WebDavDraft(" https://dav.example.com/dav ", "/a//./b/", "demo", proxyMode = WebDavProxyMode.NEVER)
        fun patch(draft: WebDavDraft) = draft.toPatchJson().getValue("webdav").jsonObject.also {
            assertFalse(it.values.contains(JsonNull))
        }
        val unchanged = patch(base)
        assertEquals(setOf("url", "directory", "username", "proxy_mode", "max_snapshots"), unchanged.keys)
        assertEquals(JsonPrimitive("https://dav.example.com/dav"), unchanged["url"])
        assertEquals(JsonPrimitive("a/b"), unchanged["directory"])
        assertEquals(JsonPrimitive("never"), unchanged["proxy_mode"])
        assertEquals(JsonPrimitive(0), unchanged["max_snapshots"])
        val set = base.withClearPassword(true).withPasswordInput("fake-password")
        assertFalse(set.clearPassword)
        assertEquals(JsonPrimitive("fake-password"), patch(set)["password"])
        assertFalse("clear_password" in patch(set))
        assertFalse(set.toString().contains("fake-password"))
        val clear = set.withClearPassword(true)
        assertEquals("", clear.passwordInput)
        assertEquals(JsonPrimitive(true), patch(clear)["clear_password"])
        assertFalse("password" in patch(clear))
        assertEquals(unchanged, patch(clear.withClearPassword(false)))
    }

    @Test fun draftDirtyCheckUsesNormalizedInputsAndSavedPasswordPresence() {
        val saved = PublicWebDavConfig("https://dav.example.com", "a/b", "demo", hasPassword = true, maxSnapshots = 3)
        val same = WebDavDraft.fromConfig(saved).copy(url = " ${saved.url} ", directory = "a/./b", maxSnapshotsText = " 3 ")
        assertFalse(same.hasUnsavedChanges(saved))
        assertFalse(same.copy(url = "${saved.url}/dav///").hasUnsavedChanges(saved.copy(url = "${saved.url}/dav")))
        assertFalse(same.copy(url = "${saved.url}///").hasUnsavedChanges(saved.copy(url = "${saved.url}/")))
        assertTrue(same.copy(url = "${saved.url}/").hasUnsavedChanges(saved))
        assertTrue(same.copy(url = "").hasUnsavedChanges(saved))
        assertTrue(same.copy(directory = "b").hasUnsavedChanges(saved))
        assertTrue(same.copy(username = "Demo").hasUnsavedChanges(saved))
        assertTrue(same.copy(proxyMode = WebDavProxyMode.ALWAYS).hasUnsavedChanges(saved))
        assertTrue(same.copy(maxSnapshotsText = "invalid").hasUnsavedChanges(saved))
        assertTrue(same.withPasswordInput("fake").hasUnsavedChanges(saved))
        assertTrue(same.withClearPassword(true).hasUnsavedChanges(saved))
        assertFalse(same.withClearPassword(true).hasUnsavedChanges(saved.copy(hasPassword = false)))
    }

    @Test fun localBackupArchiveComparesContentsAndDoesNotPrintThem() {
        val bytes = byteArrayOf(80, 75, 3, 4)
        val archive = LocalBackupArchive(bytes, "fixture.zip")
        val same = LocalBackupArchive(bytes.copyOf(), "fixture.zip")

        assertEquals(archive, same)
        assertEquals(archive.hashCode(), same.hashCode())
        assertNotEquals(archive, same.copy(bytes = byteArrayOf(80, 75, 3, 5)))
        assertNotEquals(archive, same.copy(displayName = "other.zip"))
        assertEquals("LocalBackupArchive(size=4)", archive.toString())
    }

    @Test fun wireModelsDecodeSnakeCaseAndOptionalFields() {
        val json = Json { ignoreUnknownKeys = true }
        val config = json.decodeFromString<BackupConfig>("""{"webdav":{"has_password":true,"plaintext_http":true,"max_snapshots":8,"password":"fake"}}""")
        assertTrue(config.webdav.hasPassword)
        assertTrue(config.webdav.plaintextHttp)
        assertEquals(8, config.webdav.maxSnapshots)
        assertFalse(json.encodeToString(config).contains("\"password\""))
        val preview = json.decodeFromString<BackupPreview>("""{"manifest":{"created_at":"2026-07-09","summary":{"rule_files":5,"local_rule_files":2,"remote_rule_files":3,"catalog_groups":1,"catalog_nodes":10}},"size":4294967296}""")
        assertEquals("2026-07-09", preview.manifest.createdAt)
        assertEquals("", preview.manifest.moduleVersion)
        assertEquals(BackupSummary(5, 2, 3, 1, 10), preview.manifest.summary)
        assertEquals(4_294_967_296L, preview.size)
    }

    @Test fun boundedReaderRejectsEmptyAndOversizedButAcceptsExactlyFourMiB() = runBlocking {
        val maximum = ByteArray(MAX_BACKUP_UPLOAD_BYTES) { (it % 251).toByte() }
        assertArrayEquals(maximum, BackupFileStore.readBoundedZip(maximum.inputStream()))
        assertTrue(runCatching {
            BackupFileStore.readBoundedZip(ByteArray(MAX_BACKUP_UPLOAD_BYTES + 1).inputStream())
        }.exceptionOrNull() is BackupArchiveTooLargeException)
        assertTrue(runCatching { BackupFileStore.readBoundedZip(byteArrayOf().inputStream()) }
            .exceptionOrNull() is BackupEmptyFileException)
    }

    @Test fun boundedReaderChecksCancellationBetweenChunks() = runBlocking {
        var reads = 0
        var failure: Throwable? = null
        val reading = launch {
            val handle: Job = currentCoroutineContext().job
            val input = object : InputStream() {
                override fun read() = error("应使用缓冲读取")
                override fun read(buffer: ByteArray, offset: Int, length: Int): Int {
                    reads++
                    if (reads == 1) handle.cancel()
                    buffer[offset] = 0
                    return 1
                }
            }
            failure = runCatching { BackupFileStore.readBoundedZip(input) }.exceptionOrNull()
        }
        reading.join()
        assertEquals(1, reads)
        assertTrue(failure is CancellationException)
    }

    @Test fun suggestedExportFilenameUsesUTC() {
        val instant = Instant.parse("2026-07-09T10:11:12+08:00")
        assertEquals("netproxy-backup-20260709-021112.zip", BackupFileStore.suggestedExportFilename(instant))
    }
}
