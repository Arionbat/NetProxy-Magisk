package module

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/catalog"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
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
	for _, mode := range []string{"stopped", "running", "stop_failure", "install_failure", "check_failure", "restart_failure"} {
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
				if mode == "restart_failure" && starts == 1 {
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
			rolledBack := mode == "restart_failure" || mode == "install_failure"
			if res.RolledBack != rolledBack || res.Restarted != (rolledBack || mode == "running") {
				t.Fatal(res)
			}
			wantStops := 1
			if mode == "check_failure" || mode == "stopped" {
				wantStops = 0
			}
			wantStarts := map[string]int{"restart_failure": 2, "running": 1, "install_failure": 1}[mode]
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
	if _, err = ExportBackupFile(t.Context(), o, nil, t.TempDir()); err == nil {
		t.Fatal("接受非普通目标")
	}
}
