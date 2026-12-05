package module

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/catalog"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/worker"
)

func backupFixture(t *testing.T) Options {
	t.Helper()
	o := newTestOptions(t.TempDir())
	o.StateFile = filepath.Join(o.ModuleDir, "dev", "service.json")
	o.SingBoxPath = fakeSingBox(t)
	src := NewOptions(filepath.Join("..", "..", "..", "..", "module"))
	for _, s := range backup.AllSections() {
		if err := copyBackupSection(t.Context(), s, backupSectionPath(src, s), backupSectionPath(o, s)); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func packedFixture(t *testing.T, o Options, sections ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	if _, err := ExportBackup(t.Context(), o, sections, &b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestBackupRestoreLifecycle(t *testing.T) {
	for _, mode := range []string{"stopped", "running", "stop_failure", "stop_forced", "start_forced", "rollback_start_forced", "install_failure", "check_failure", "restart_failure"} {
		t.Run(mode, func(t *testing.T) {
			o := backupFixture(t)
			archive := packedFixture(t, o)
			original, err := os.ReadFile(o.ModuleConfig)
			if err != nil {
				t.Fatal(err)
			}
			old := append(bytes.Clone(original), '\n')
			if err = os.WriteFile(o.ModuleConfig, old, 0o600); err != nil {
				t.Fatal(err)
			}
			if err = catalog.EnsureGroup(t.Context(), catalog.GroupOptions{Root: o.CatalogRoot, GroupID: "later", Name: "later", Type: "local"}); err != nil {
				t.Fatal(err)
			}
			history := filepath.Join(o.CatalogRoot, "later", "history.jsonl")
			if err = os.WriteFile(history, []byte("preserved"), 0o600); err != nil {
				t.Fatal(err)
			}
			locked := filepath.Join(paths.SingBoxRulesDir(o.SingBoxDir), "reader.lock")
			if err = os.WriteFile(locked, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			before, _ := os.Stat(locked)
			oldRunning, oldStop, oldStart := configProcessRunning, backupStop, backupStart
			t.Cleanup(func() { configProcessRunning, backupStop, backupStart = oldRunning, oldStop, oldStart })
			configProcessRunning = func(string) bool { return mode != "stopped" }
			stops, starts := 0, 0
			backupStop = func(context.Context, Options) error {
				stops++
				if mode == "install_failure" {
					list, e := filepath.Glob(filepath.Join(filepath.Dir(o.ModuleConfig), ".backup-restore-*", "next"))
					if e != nil || len(list) != 1 {
						t.Fatal(list, e)
					}
					if e = os.Remove(list[0]); e != nil {
						t.Fatal(e)
					}
				}
				if mode == "stop_failure" {
					return errors.New("模拟停止失败")
				}
				if mode == "stop_forced" {
					return ErrForcedTermination
				}
				return nil
			}
			backupStart = func(ctx context.Context, opt Options) error {
				starts++
				if len(opt.configEditors) != 3 {
					t.Fatal("未复用配置锁")
				}
				child, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				unlock, err := catalog.AcquireRoot(child, opt.CatalogRoot)
				if err != nil {
					t.Fatal("启动前未释放 Catalog", err)
				}
				unlock()
				if mode == "start_forced" || mode == "rollback_start_forced" && starts == 2 {
					return ErrForcedTermination
				}
				if (mode == "restart_failure" || mode == "rollback_start_forced") && starts == 1 {
					return errors.New("模拟启动失败")
				}
				return nil
			}
			if mode == "check_failure" {
				t.Setenv("NETPROXY_FAKE_SING_BOX_FAIL", "1")
			}
			res, err := RestoreBackupReaderAt(t.Context(), o, bytes.NewReader(archive), int64(len(archive)), nil)
			success := mode == "stopped" || mode == "running"
			if (err == nil) != success {
				t.Fatal(res, err)
			}
			got, _ := os.ReadFile(o.ModuleConfig)
			if success {
				if !bytes.Equal(got, original) {
					t.Fatal("未恢复备份")
				}
				if _, err = os.Stat(history); !os.IsNotExist(err) {
					t.Fatal("保留了旧分组")
				}
			} else {
				if !bytes.Equal(got, old) {
					t.Fatal("失败修改了配置")
				}
				if got, _ := os.ReadFile(history); string(got) != "preserved" {
					t.Fatal("回滚丢失历史")
				}
			}
			restarted := mode == "restart_failure" || mode == "install_failure" || mode == "running"
			rolledBack := mode == "restart_failure" || mode == "install_failure" || mode == "start_forced" || mode == "rollback_start_forced"
			if strings.HasSuffix(mode, "_forced") {
				e, ok := errors.AsType[*backup.Error](err)
				if !ok || e.Code != "backup.cleanup_unconfirmed" || e.HTTPStatus != 500 {
					t.Fatal(err)
				}
				data, ok := e.Data.(BackupRestoreResult)
				if !ok || data.RolledBack != rolledBack || data.Restarted {
					t.Fatal(data)
				}
				tx, err := readConfigApply(o)
				if err != nil || tx.journal.Phase != "cleanup_failed" || !tx.journal.KeepStopped || tx.journal.WasRunning {
					t.Fatal(tx, err)
				}
				if err = recoverConfigApply(t.Context(), o); !errors.Is(err, ErrForcedTermination) {
					t.Fatal("同次开机不应恢复", err)
				}
				if err = filepath.WalkDir(o.ModuleDir, func(path string, d fs.DirEntry, err error) error {
					if err == nil && strings.HasPrefix(d.Name(), ".backup-restore-") {
						t.Errorf("残留回滚副本: %s", path)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else if mode == "stop_failure" {
				e, ok := errors.AsType[*backup.Error](err)
				if !ok || e.Code != "backup.restore_failed" || e.HTTPStatus != 500 {
					t.Fatal(err)
				}
			}
			if res.RolledBack != rolledBack || res.Restarted != restarted {
				t.Fatal(res)
			}
			wantStops := 1
			if mode == "check_failure" || mode == "stopped" {
				wantStops = 0
			}
			wantStarts := map[string]int{"restart_failure": 2, "running": 1, "install_failure": 1, "start_forced": 1, "rollback_start_forced": 2}[mode]
			if stops != wantStops || starts != wantStarts {
				t.Fatalf("stop/start = %d/%d", stops, starts)
			}
			after, e := os.Stat(locked)
			if e != nil || !os.SameFile(before, after) {
				t.Fatal("锁 inode 变化")
			}
		})
	}
}

func TestBackupConfigExcludedFromDiagnostics(t *testing.T) {
	o := backupFixture(t)
	secret := "private-backup-password"
	cfg, err := SaveBackupConfig(t.Context(), o, backup.ConfigPatch{WebDAV: &backup.WebDAVPatch{Password: &secret}})
	if err != nil || !cfg.WebDAV.HasPassword {
		t.Fatal(cfg, err)
	}
	var output bytes.Buffer
	if err = ExportDiagnostics(o, &output); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&output)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tarball := tar.NewReader(gz)
	for {
		h, e := tarball.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(tarball)
		if e != nil || strings.HasSuffix(h.Name, "backup.json") || bytes.Contains(data, []byte(secret)) {
			t.Fatal("诊断包泄露备份配置", h.Name)
		}
	}
}

func TestBackupWakeAfterCommit(t *testing.T) {
	oldRunning, oldStop, oldStart, oldWake := configProcessRunning, backupStop, backupStart, backupWake
	t.Cleanup(func() {
		configProcessRunning, backupStop, backupStart, backupWake = oldRunning, oldStop, oldStart, oldWake
	})
	backupStop = func(context.Context, Options) error { return nil }
	o := backupFixture(t)
	for _, running := range []bool{false, true} {
		configProcessRunning = func(string) bool { return running }
		for _, section := range []string{backup.SectionModule, backup.SectionCatalog, backup.SectionRules} {
			restarted, calls := false, 0
			backupStart = func(context.Context, Options) error { restarted = true; return nil }
			backupWake = func(worker.Options) error {
				if restarted != running {
					t.Fatal("事务完成前唤醒 Worker")
				}
				calls++
				return errors.New("忽略唤醒失败")
			}
			tx := backupRestoreTransaction{}
			_, err := tx.apply(t.Context(), o, BackupRestoreResult{Sections: []string{section}})
			want := 1
			if section == backup.SectionRules {
				want = 0
			}
			if err != nil || calls != want {
				t.Fatalf("running=%t section=%s calls=%d: %v", running, section, calls, err)
			}
		}
	}
}

func TestBackupCandidateDiagnostics(t *testing.T) {
	o := backupFixture(t)
	o.SingBoxPath = filepath.Join(t.TempDir(), "check")
	if err := os.WriteFile(o.SingBoxPath, []byte("#!/bin/sh\necho 'FATAL invalid upstream https://fixture.invalid/private?token=testsecret' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := prepareBackupCandidate(t.Context(), o, o, t.TempDir(), []string{backup.SectionModule})
	e, ok := errors.AsType[*backup.Error](err)
	if !ok || e.Code != "backup.validation_failed" || e.HTTPStatus != 422 {
		t.Fatal(err)
	}
	data, _ := e.Data.(map[string]any)
	cause, _ := data["cause"].(string)
	if !strings.Contains(cause, "invalid upstream") || strings.Contains(cause, "testsecret") || strings.Contains(cause, "fixture.invalid") || !strings.Contains(e.Message, cause) {
		t.Fatal(e)
	}
}

func TestBackupValidateSubscriptionURL(t *testing.T) {
	o := backupFixture(t)
	path := filepath.Join(o.CatalogRoot, "default", "meta.json")
	meta, err := catalog.LoadMetadataLocked(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	meta.Type = "subscription"
	for _, u := range []string{"  ", "ftp://fixture.invalid", "https:///missing-host"} {
		meta.URL = u
		if err := catalog.SaveMetadataAtomicLocked(path, meta); err != nil {
			t.Fatal(err)
		}
		err := validateBackup(t.Context(), o, false)
		e, ok := errors.AsType[*backup.Error](err)
		if !ok || e.Code != "backup.validation_failed" || !strings.Contains(e.Message, "HTTP(S) URL") {
			t.Fatal(u, err)
		}
	}
}

func TestBackupPartialInboundValidation(t *testing.T) {
	o := backupFixture(t)
	b, err := os.ReadFile(o.InboundConfig)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte("socket_assign"), []byte("invalid_data_plane"), 1)
	if err = os.WriteFile(o.InboundConfig, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = prepareBackupCandidate(t.Context(), o, o, t.TempDir(), []string{backup.SectionModule}); err != nil {
		t.Fatal(err)
	}
	if _, err = prepareBackupCandidate(t.Context(), o, o, t.TempDir(), []string{backup.SectionInbound}); err == nil {
		t.Fatal("接受无效的非活动入站模板")
	}
}

func TestBackupAuditBoundaries(t *testing.T) {
	o := backupFixture(t)
	out := filepath.Join(t.TempDir(), "module.zip")
	archive := packedFixture(t, o, backup.SectionModule)
	if err := os.WriteFile(out, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			w.WriteHeader(201)
		case "GET":
			_, _ = w.Write(archive)
		default:
			t.Errorf("意外请求 %s", r.Method)
			w.WriteHeader(405)
		}
	}))
	defer server.Close()
	mode := "never"
	if _, err := SaveBackupConfig(t.Context(), o, backup.ConfigPatch{WebDAV: &backup.WebDAVPatch{URL: &server.URL, ProxyMode: &mode}}); err != nil {
		t.Fatal(err)
	}
	logPath := paths.New(o.ModuleDir).ServiceLog()
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBackupConfig(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := PreviewBackupLocal(t.Context(), o, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("只读操作创建日志", err)
	}
	pushed, err := PushBackupWebDAV(t.Context(), o, []string{backup.SectionModule})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreBackupRemote(t.Context(), o, pushed.Filename, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(b)
	if strings.Count(content, "[backup]") != 2 || strings.Count(content, "[backup.push]") != 1 || strings.Count(content, "[backup.pull]") != 1 {
		t.Fatal(content)
	}
}

func TestBackupManifestUsesModuleVersion(t *testing.T) {
	o := backupFixture(t)
	o.ManagerVersion = "manager-9.9"
	if err := os.WriteFile(paths.New(o.ModuleDir).ModuleProp(), []byte("version=v8.7.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := ExportBackup(t.Context(), o, []string{backup.SectionModule}, io.Discard)
	if err != nil || manifest.ModuleVersion != "v8.7.4" {
		t.Fatalf("导出版本 = %q，错误 = %v", manifest.ModuleVersion, err)
	}
}

func TestBackupFileModesAndPartialRestore(t *testing.T) {
	o := backupFixture(t)
	out := filepath.Join(t.TempDir(), "backup.zip")
	res, err := ExportBackupFile(t.Context(), o, []string{"module"}, out)
	if err != nil || res.Size == 0 {
		t.Fatal(res, err)
	}
	st, _ := os.Stat(out)
	if st.Mode().Perm() != 0600 {
		t.Fatal(st.Mode())
	}
	preview, err := PreviewBackupFile(t.Context(), out)
	if err != nil || preview.Files != 1 {
		t.Fatal(preview, err)
	}
	if _, err = RestoreBackupFile(t.Context(), o, out, []string{"rules"}); err == nil {
		t.Fatal("接受缺失分项")
	}
	if _, err = RestoreBackupFile(t.Context(), o, out, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, msg string }{{"  ", "备份输出路径不能为空"}, {t.TempDir(), "备份输出目标不是普通文件"}} {
		_, err := ExportBackupFile(t.Context(), o, nil, tc.path)
		e, ok := errors.AsType[*backup.Error](err)
		if !ok || e.Code != "backup.invalid" || e.HTTPStatus != 400 || e.Message != tc.msg {
			t.Fatal(err)
		}
	}
}
