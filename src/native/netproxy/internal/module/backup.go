package module

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/catalog"
	moduleconfig "github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/config"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/inbound"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/logfile"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/provider"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/subscription"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/worker"
)

const maxRemoteBackupBytes = 64 << 20

var backupStop = configStop
var backupStart = StartService
var backupWake = worker.Wake

type BackupExportResult struct {
	Path     string          `json:"path,omitempty"`
	Size     int64           `json:"size"`
	Manifest backup.Manifest `json:"manifest"`
}

type BackupPushResult struct {
	Filename string          `json:"filename"`
	Size     int64           `json:"size"`
	Manifest backup.Manifest `json:"manifest"`
	Pruned   []string        `json:"pruned"`
	Warnings []string        `json:"warnings"`
}

type BackupRestoreResult struct {
	Sections   []string        `json:"sections"`
	WasRunning bool            `json:"was_running"`
	Restarted  bool            `json:"restarted"`
	RolledBack bool            `json:"rolled_back"`
	Manifest   backup.Manifest `json:"manifest"`
	Warnings   []string        `json:"warnings,omitempty"`
}

func backupError(code, msg string, status int) *backup.Error {
	return &backup.Error{Code: "backup." + code, Message: msg, HTTPStatus: status}
}

func backupAudit(o Options, action string, err *error) {
	// 文件名、预检的内核诊断和远端响应均可能包含用户私有数据，只记录稳定分类。
	if *err != nil {
		code := "backup.failed"
		if e, ok := errors.AsType[*backup.Error](*err); ok {
			code = e.Code
		}
		logEventWithCode(o, "ERROR", "backup", "backup."+action, "failed", code, "备份操作失败")
		return
	}
	logOperation(o, "backup", "backup."+action, "备份操作完成", false, nil)
}

func backupConfig(ctx context.Context, o Options, patch *backup.ConfigPatch, save bool) (backup.Config, error) {
	if o.BackupConfig == "" {
		return backup.Config{}, backupError("config_invalid", "缺少备份配置路径", 400)
	}
	lock, err := moduleconfig.Lock(ctx, o.BackupConfig)
	if err != nil {
		return backup.Config{}, err
	}
	defer lock.Release()
	cfg, err := backup.LoadConfig(o.BackupConfig)
	if err == nil && patch != nil {
		cfg, err = backup.ApplyPatch(cfg, *patch)
	}
	if err == nil && save {
		err = backup.SaveConfigAtomic(o.BackupConfig, cfg)
	}
	return cfg, err
}

func ReadBackupConfig(ctx context.Context, o Options) (backup.PublicConfig, error) {
	cfg, err := backupConfig(ctx, o, nil, false)
	return cfg.Public(), err
}

func SaveBackupConfig(ctx context.Context, o Options, p backup.ConfigPatch) (public backup.PublicConfig, err error) {
	defer backupAudit(o, "config_saved", &err)
	cfg, err := backupConfig(ctx, o, &p, true)
	return cfg.Public(), err
}

func backupProxyURL(o Options) string {
	if o.BackupProxyURL != "" {
		return o.BackupProxyURL
	}
	return "http://127.0.0.1:7080"
}

func backupClient(ctx context.Context, o Options, patch *backup.ConfigPatch) (*backup.WebDAVClient, backup.Config, error) {
	cfg, err := backupConfig(ctx, o, patch, false)
	if err != nil {
		return nil, cfg, err
	}
	client, err := backup.NewWebDAVClient(cfg.WebDAV, backupProxyURL(o))
	return client, cfg, err
}

func TestBackupWebDAV(ctx context.Context, o Options, patch *backup.ConfigPatch) (public backup.PublicConfig, err error) {
	defer backupAudit(o, "test", &err)
	client, cfg, err := backupClient(ctx, o, patch)
	if err == nil {
		defer client.Close()
		err = client.Test(ctx)
	}
	return cfg.Public(), err
}

var backupGroupID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func backupGroups(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		id := e.Name()
		if id == "staging" || strings.Contains(id, "..") || !backupGroupID.MatchString(id) {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			return nil, backupError("validation_failed", "Catalog 分组不得为符号链接", 422)
		}
		if e.IsDir() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func lockBackupCatalog(ctx context.Context, root string, extra []string) (func(), error) {
	// 枚举与根锁之间可能新增分组；在根锁内复核，不能持根锁补拿分组锁。
	for {
		ids, err := backupGroups(root)
		if err != nil {
			return nil, err
		}
		ids = append(ids, extra...)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		var locks []func()
		release := sync.OnceFunc(func() {
			for _, unlock := range slices.Backward(locks) {
				unlock()
			}
		})
		for _, id := range ids {
			unlock, err := catalog.Acquire(ctx, root, id)
			if err != nil {
				release()
				return nil, err
			}
			locks = append(locks, unlock)
		}
		unlock, err := catalog.AcquireRoot(ctx, root)
		if err != nil {
			release()
			return nil, err
		}
		locks = append(locks, unlock)
		if err = catalog.RecoverLocked(root); err != nil {
			release()
			return nil, err
		}
		current, err := backupGroups(root)
		if err != nil {
			release()
			return nil, err
		}
		covered := true
		for _, id := range current {
			if _, found := slices.BinarySearch(ids, id); !found {
				covered = false
				break
			}
		}
		if covered {
			return release, nil
		}
		release()
		if err = ctx.Err(); err != nil {
			return nil, err
		}
	}
}

func lockBackupConfigs(ctx context.Context, o Options) (Options, func(), error) {
	return lockConfigFiles(ctx, o, o.InboundConfig, o.ModuleConfig, paths.SingBoxConfig(o.SingBoxDir))
}

func ExportBackup(ctx context.Context, o Options, sections []string, output io.Writer) (manifest backup.Manifest, err error) {
	defer backupAudit(o, "export", &err)
	return packBackup(ctx, o, sections, output)
}

func packBackup(ctx context.Context, o Options, sections []string, output io.Writer) (manifest backup.Manifest, err error) {
	if err = o.validate(); err != nil {
		return
	}
	_, release, err := lockBackupConfigs(ctx, o)
	if err != nil {
		return
	}
	defer release()
	unlock, err := lockBackupCatalog(ctx, o.CatalogRoot, nil)
	if err != nil {
		return
	}
	defer unlock()
	return backup.Pack(ctx, backup.Sources{ModuleConfig: o.ModuleConfig, InboundConfig: o.InboundConfig, SingBoxDir: o.SingBoxDir, CatalogRoot: o.CatalogRoot, ModuleProp: paths.New(o.ModuleDir).ModuleProp()}, sections, "", time.Now(), output)
}

func ExportBackupFile(ctx context.Context, o Options, sections []string, destination string) (res BackupExportResult, err error) {
	defer backupAudit(o, "export", &err)
	return exportBackupFile(ctx, o, sections, destination)
}

func inspectBackupExportTarget(destination string) error {
	if strings.TrimSpace(destination) == "" {
		return backupError("invalid", "备份输出路径不能为空", 400)
	}
	st, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return backupError("invalid", "备份输出目标不是普通文件", 400)
	}
	return nil
}

func exportBackupFile(ctx context.Context, o Options, sections []string, destination string) (res BackupExportResult, err error) {
	if err = inspectBackupExportTarget(destination); err != nil {
		return
	}
	dir := filepath.Dir(destination)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".netproxy-backup-")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	res.Manifest, err = packBackup(ctx, o, sections, f)
	if err == nil {
		var st fs.FileInfo
		st, err = f.Stat()
		if err == nil {
			res.Size = st.Size()
		}
	}
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return
	}
	err = os.Rename(f.Name(), destination)
	res.Path = destination
	return
}

func openBackup(path string) (*os.File, int64, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, 0, backupError("archive_invalid", "备份来源不是可读普通文件", 422)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, backupError("archive_invalid", "无法打开备份文件", 422)
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		f.Close()
		return nil, 0, backupError("archive_invalid", "备份来源已变化", 422)
	}
	return f, actual.Size(), nil
}

func PreviewBackupReader(r io.ReaderAt, size int64) (backup.Preview, error) {
	return backup.Inspect(r, size)
}

type backupReaderAt struct {
	ctx context.Context
	io.ReaderAt
}

func (r backupReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReaderAt.ReadAt(p, off)
}

func PreviewBackupLocal(ctx context.Context, _ Options, path string) (backup.Preview, error) {
	return PreviewBackupFile(ctx, path)
}

func PreviewBackupFile(ctx context.Context, path string) (backup.Preview, error) {
	if err := ctx.Err(); err != nil {
		return backup.Preview{}, err
	}
	f, size, err := openBackup(path)
	if err != nil {
		return backup.Preview{}, err
	}
	defer f.Close()
	preview, err := PreviewBackupReader(backupReaderAt{ctx, f}, size)
	if ctx.Err() != nil {
		return backup.Preview{}, ctx.Err()
	}
	return preview, err
}

func backupDownload(ctx context.Context, o Options, name string) (string, func(), error) {
	if !backup.IsSnapshotFilename(name) {
		return "", nil, backupError("invalid", "快照文件名无效", 400)
	}
	c, _, err := backupClient(ctx, o, nil)
	if err != nil {
		return "", nil, err
	}
	defer c.Close()
	dir, err := os.MkdirTemp("", "netproxy-backup-download-")
	if err != nil {
		return "", nil, err
	}
	clean := func() { os.RemoveAll(dir) }
	file := filepath.Join(dir, name)
	if _, err = c.Download(ctx, name, file, maxRemoteBackupBytes); err != nil {
		clean()
		return "", nil, err
	}
	return file, clean, nil
}

func PreviewBackupRemote(ctx context.Context, o Options, name string) (preview backup.Preview, err error) {
	path, clean, err := backupDownload(ctx, o, name)
	if err != nil {
		return
	}
	defer clean()
	return PreviewBackupFile(ctx, path)
}

func RestoreBackupRemote(ctx context.Context, o Options, name string, sections []string) (result BackupRestoreResult, err error) {
	defer backupAudit(o, "pull", &err)
	path, clean, err := backupDownload(ctx, o, name)
	if err != nil {
		return
	}
	defer clean()
	return restoreBackupFile(ctx, o, path, sections)
}

func ListBackupWebDAV(ctx context.Context, o Options) (snapshots []backup.RemoteSnapshot, err error) {
	c, _, err := backupClient(ctx, o, nil)
	if err != nil {
		return
	}
	defer c.Close()
	snapshots, err = c.List(ctx)
	if err == nil && snapshots == nil {
		snapshots = []backup.RemoteSnapshot{}
	}
	return snapshots, err
}

func DeleteBackupWebDAV(ctx context.Context, o Options, name string) (err error) {
	defer backupAudit(o, "delete", &err)
	if !backup.IsSnapshotFilename(name) {
		return backupError("invalid", "快照文件名无效", 400)
	}
	c, _, err := backupClient(ctx, o, nil)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Delete(ctx, name)
}

func PushBackupWebDAV(ctx context.Context, o Options, sections []string) (result BackupPushResult, err error) {
	defer backupAudit(o, "push", &err)
	result.Pruned = []string{}
	result.Warnings = []string{}
	client, cfg, err := backupClient(ctx, o, nil)
	if err != nil {
		return
	}
	defer client.Close()
	dir, err := os.MkdirTemp("", "netproxy-backup-push-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	result.Filename = backup.SnapshotFilename(time.Now())
	file := filepath.Join(dir, result.Filename)
	packed, err := exportBackupFile(ctx, o, sections, file)
	if err != nil {
		return
	}
	result.Manifest, result.Size = packed.Manifest, packed.Size
	if err = client.Upload(ctx, result.Filename, file); err != nil {
		return
	}
	if cfg.WebDAV.MaxSnapshots > 0 {
		var pruneErr error
		result.Pruned, pruneErr = client.Prune(ctx, cfg.WebDAV.MaxSnapshots)
		if result.Pruned == nil {
			result.Pruned = []string{}
		}
		if pruneErr != nil {
			result.Warnings = []string{"快照已上传，但清理旧快照失败"}
			logEventWithCode(o, "WARN", "backup", "backup.prune", "partial", "backup.prune_failed", "清理旧快照失败")
		}
	}
	return
}

func backupSectionPath(o Options, section string) string {
	switch section {
	case backup.SectionModule:
		return o.ModuleConfig
	case backup.SectionInbound:
		return o.InboundConfig
	case backup.SectionSingBoxConfig:
		return paths.SingBoxConfig(o.SingBoxDir)
	case backup.SectionRules:
		return paths.SingBoxRulesDir(o.SingBoxDir)
	case backup.SectionCatalog:
		return o.CatalogRoot
	}
	panic("未归一化的备份分项")
}

func copyBackupTree(ctx context.Context, src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if strings.HasSuffix(d.Name(), ".lock") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return backupError("validation_failed", "候选配置含非普通文件", 422)
		}
		if err = os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		in, e := os.Open(path)
		if e != nil {
			return e
		}
		defer in.Close()
		out, e := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, in)
		return errors.Join(e, out.Close())
	})
}

func copyBackupSection(ctx context.Context, section, src, dst string) error {
	if section != backup.SectionCatalog {
		return copyBackupTree(ctx, src, dst)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	ids, err := backupGroups(src)
	if err != nil {
		return err
	}
	for _, id := range ids {
		for _, name := range []string{"meta.json", "provider.json"} {
			if err = copyBackupTree(ctx, filepath.Join(src, id, name), filepath.Join(dst, id, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateBackup(ctx context.Context, o Options, validateAllInbound bool) error {
	if _, err := moduleconfig.LoadModule(o.ModuleConfig); err != nil {
		return err
	}
	if validateAllInbound {
		raw, err := os.ReadFile(o.InboundConfig)
		if err != nil {
			return err
		}
		if err := inbound.Validate(raw, ""); err != nil {
			return err
		}
	} else if _, err := inbound.Load(o.InboundConfig); err != nil {
		return err
	}
	ids, err := backupGroups(o.CatalogRoot)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, id := range ids {
		meta, err := catalog.LoadMetadataLocked(filepath.Join(o.CatalogRoot, id, "meta.json"), id)
		if err != nil {
			return err
		}
		doc, err := catalog.GroupProvider(ctx, o.CatalogRoot, id)
		if err != nil {
			return err
		}
		if meta.ID != id || !catalog.ValidProviderName(meta.Name) || names[meta.Name] || meta.NodeCount != len(provider.Inspect(doc)) || (meta.Type != "subscription" && meta.Type != "local") {
			return backupError("validation_failed", "Catalog 分组元数据与节点不一致", 422)
		}
		if meta.Type == "subscription" {
			rawURL := strings.TrimSpace(meta.URL)
			u, err := url.Parse(rawURL)
			if err != nil || rawURL == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
				return backupError("validation_failed", "订阅元数据缺少有效的 HTTP(S) URL", 422)
			}
			if err := subscription.ValidateSettings(meta.UpdateInterval, meta.UpdateViaProxy, meta.Timeout); err != nil {
				return err
			}
		}
		names[meta.Name] = true
	}
	// Prepare 自身调用 BuildRuntime，使用候选目录下的 Provider 绝对路径。
	prepared, err := Prepare(ctx, o)
	if err != nil {
		return err
	}
	return checkPreparedConfiguration(ctx, o, prepared)
}

type backupSwap struct {
	target, dir                             string
	hasOld, hasNew, isDir, moved, installed bool
}

func prepareBackupSwap(ctx context.Context, target, source string) (swap *backupSwap, err error) {
	parent := filepath.Dir(target)
	if err = os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, ".backup-restore-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	item := &backupSwap{target: target, dir: dir, hasNew: source != ""}
	st, err := os.Lstat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		item.hasOld = true
		item.isDir = st.IsDir()
		if !st.Mode().IsRegular() && !item.isDir {
			return nil, backupError("restore_failed", "拒绝替换非普通目标", 422)
		}
	}
	next := filepath.Join(dir, "next")
	if item.hasNew {
		if err = copyBackupTree(ctx, source, next); err != nil {
			return nil, err
		}
		newStat, err := os.Stat(next)
		if err != nil {
			return nil, err
		}
		if item.hasOld && item.isDir != newStat.IsDir() {
			return nil, backupError("restore_failed", "备份目标类型不一致", 422)
		}
	}
	if item.hasOld && item.isDir {
		// 目录交换时保留已有锁的 inode；若移除整个分组会破坏锁路径，则在停服前拒绝。
		err = filepath.WalkDir(target, func(path string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if !strings.HasSuffix(d.Name(), ".lock") {
				return nil
			}
			if !item.hasNew || !d.Type().IsRegular() {
				return backupError("restore_failed", "不能移动正被保留的锁路径", 409)
			}
			rel, e := filepath.Rel(target, path)
			if e != nil {
				return e
			}
			dst := filepath.Join(next, rel)
			if e = os.MkdirAll(filepath.Dir(dst), 0o700); e != nil {
				return e
			}
			return os.Link(path, dst)
		})
		if err != nil {
			return nil, err
		}
	} else if item.hasOld {
		if err = os.Link(target, filepath.Join(dir, "old")); err != nil {
			return nil, err
		}
	}
	return item, nil
}

func (s *backupSwap) install() error {
	if s.hasOld && s.isDir {
		if err := os.Rename(s.target, filepath.Join(s.dir, "old")); err != nil {
			return err
		}
		s.moved = true
	}
	if s.hasNew {
		if err := os.Rename(filepath.Join(s.dir, "next"), s.target); err != nil {
			return err
		}
		s.installed = true
	}
	return nil
}

func (s *backupSwap) undo() error {
	if s.installed && (!s.hasOld || s.isDir) {
		if err := os.Rename(s.target, filepath.Join(s.dir, "rejected")); err != nil {
			return err
		}
	}
	if s.moved || (s.hasOld && s.installed) {
		return os.Rename(filepath.Join(s.dir, "old"), s.target)
	}
	return nil
}

func RestoreBackupFile(ctx context.Context, o Options, path string, sections []string) (result BackupRestoreResult, err error) {
	defer backupAudit(o, "import", &err)
	return restoreBackupFile(ctx, o, path, sections)
}

func restoreBackupFile(ctx context.Context, o Options, path string, sections []string) (result BackupRestoreResult, err error) {
	f, size, err := openBackup(path)
	if err != nil {
		return
	}
	defer f.Close()
	return RestoreBackupReaderAt(ctx, o, f, size, sections)
}

func RestoreBackupReaderAt(ctx context.Context, o Options, r io.ReaderAt, size int64, sections []string) (result BackupRestoreResult, err error) {
	if err = o.validate(); err != nil {
		return
	}
	dir, err := os.MkdirTemp("", "netproxy-backup-restore-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	staged := NewOptions(filepath.Join(dir, "staging"))
	preview, err := backup.Extract(backupReaderAt{ctx, r}, size, staged.ModuleDir, sections)
	if err != nil {
		return
	}
	result.Manifest = preview.Manifest
	if sections == nil {
		sections = preview.Manifest.Sections
	}
	result.Sections, err = backup.NormalizeSections(sections)
	if err != nil {
		return
	}
	var extra []string
	if slices.Contains(result.Sections, backup.SectionCatalog) {
		extra, err = backupGroups(staged.CatalogRoot)
		if err != nil {
			return
		}
	}
	o, releaseConfigs, err := lockCatalogChange(ctx, o)
	if err != nil {
		return
	}
	defer releaseConfigs()
	releaseCatalog, err := lockBackupCatalog(ctx, o.CatalogRoot, extra)
	if err != nil {
		return
	}
	tx := backupRestoreTransaction{releaseCatalog: releaseCatalog}
	defer tx.close()
	candidate, err := prepareBackupCandidate(ctx, o, staged, dir, result.Sections)
	if err != nil {
		return
	}
	if err = tx.prepare(ctx, o, candidate, result.Sections, extra); err != nil {
		return
	}
	return tx.apply(ctx, o, result)
}

func prepareBackupCandidate(ctx context.Context, o, staged Options, dir string, sections []string) (Options, error) {
	candidate := NewOptions(filepath.Join(dir, "validate"))
	candidate.SingBoxPath = o.SingBoxPath
	candidate.NetworkStateReader = o.NetworkStateReader
	candidate.StateFile = filepath.Join(candidate.RuntimeDir, "service.json")
	for _, section := range backup.AllSections() {
		src := o
		if slices.Contains(sections, section) {
			src = staged
		}
		if err := copyBackupSection(ctx, section, backupSectionPath(src, section), backupSectionPath(candidate, section)); err != nil {
			if ctx.Err() != nil {
				return Options{}, ctx.Err()
			}
			return Options{}, backupError("validation_failed", "无法构造完整候选配置树", 422)
		}
	}
	if err := validateBackup(ctx, candidate, slices.Contains(sections, backup.SectionInbound)); err != nil {
		if ctx.Err() != nil {
			return Options{}, ctx.Err()
		}
		if cause := logfile.RedactMessage(err.Error()); cause != "" {
			return Options{}, &backup.Error{Code: "backup.validation_failed", Message: "候选配置未通过预检: " + cause, Data: map[string]any{"cause": cause}, HTTPStatus: 422}
		}
		return Options{}, backupError("validation_failed", "候选配置未通过分项或 sing-box 预检", 422)
	}
	return candidate, nil
}

type backupRestoreTransaction struct {
	swaps          []*backupSwap
	groups         []string
	releaseCatalog func()
	keepRollback   bool
}

func (tx *backupRestoreTransaction) unlockCatalog() {
	if tx.releaseCatalog != nil {
		tx.releaseCatalog()
		tx.releaseCatalog = nil
	}
}

func (tx *backupRestoreTransaction) close() {
	tx.unlockCatalog()
	if !tx.keepRollback {
		for _, swap := range tx.swaps {
			os.RemoveAll(swap.dir)
		}
	}
}

func (tx *backupRestoreTransaction) prepare(ctx context.Context, o, candidate Options, sections, extra []string) error {
	add := func(target, source string) error {
		s, e := prepareBackupSwap(ctx, target, source)
		if e == nil {
			tx.swaps = append(tx.swaps, s)
		}
		return e
	}
	for _, section := range sections {
		if section != backup.SectionCatalog {
			if err := add(backupSectionPath(o, section), backupSectionPath(candidate, section)); err != nil {
				return err
			}
			continue
		}
		ids, e := backupGroups(o.CatalogRoot)
		if e != nil {
			return e
		}
		ids = append(ids, extra...)
		slices.Sort(ids)
		tx.groups = slices.Compact(ids)
		for _, id := range tx.groups {
			source := ""
			if slices.Contains(extra, id) {
				source = filepath.Join(candidate.CatalogRoot, id)
			}
			if err := add(filepath.Join(o.CatalogRoot, id), source); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordBackupCleanupFailed(o Options) error {
	dir := configTransactionPath(o)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tx := configApplyTransaction{
		journalPath: filepath.Join(dir, "journal.json"),
		journal: configApplyJournal{
			Version: 2, Phase: "cleanup_failed", Action: "switch",
			WasRunning: false, KeepStopped: true, BootID: currentBootID(),
			Static: []configFileSnapshot{}, Runtime: []configFileSnapshot{},
		},
	}
	return tx.writeJournal()
}

func (tx *backupRestoreTransaction) apply(ctx context.Context, o Options, result BackupRestoreResult) (BackupRestoreResult, error) {
	err := ctx.Err()
	if err != nil {
		return result, err
	}
	fail := func(code, msg string) error {
		return &backup.Error{Code: "backup." + code, Message: msg, Data: result, HTTPStatus: 500}
	}
	cleanupUnconfirmed := func() error { return fail("cleanup_unconfirmed", "服务清理未确认，请重启设备后重试") }
	result.WasRunning = configProcessRunning(o.SingBoxPath)
	if result.WasRunning {
		if err = backupStop(ctx, o); err != nil {
			if errors.Is(err, ErrForcedTermination) {
				_ = recordBackupCleanupFailed(o)
				return result, cleanupUnconfirmed()
			}
			return result, fail("restore_failed", "恢复前停止服务失败")
		}
	}
	for _, swap := range tx.swaps {
		if err = swap.install(); err != nil {
			break
		}
	}
	if err == nil {
		tx.unlockCatalog()
		if result.WasRunning {
			err = backupStart(ctx, o)
			result.Restarted = err == nil
		}
		if err == nil {
			if slices.Contains(result.Sections, backup.SectionModule) || slices.Contains(result.Sections, backup.SectionCatalog) {
				_ = backupWake(workerOptions(o))
			}
			return result, nil
		}
	}
	// 用户超时也不能跳过回滚。启动新服务前已释放 Catalog，收尾须按相同顺序重新加锁。
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	forced := errors.Is(err, ErrForcedTermination)
	if forced {
		// 清理未确认仍须还原静态文件，但不能在本次开机内再拉起核心。
		_ = recordBackupCleanupFailed(o)
	}
	if tx.releaseCatalog == nil {
		tx.releaseCatalog, err = lockBackupCatalog(finish, o.CatalogRoot, tx.groups)
		if err != nil {
			tx.keepRollback = true
			return result, fail("rollback_failed", "无法获取回滚锁，已保留原始副本")
		}
	}
	var rollbackErr error
	for _, swap := range slices.Backward(tx.swaps) {
		rollbackErr = errors.Join(rollbackErr, swap.undo())
	}
	if rollbackErr != nil {
		tx.keepRollback = true
		return result, fail("rollback_failed", "备份回滚未完成，已保留原始副本")
	}
	result.RolledBack = true
	tx.unlockCatalog()
	if forced {
		return result, cleanupUnconfirmed()
	}
	if result.WasRunning {
		if err = backupStart(finish, o); err != nil {
			if errors.Is(err, ErrForcedTermination) {
				_ = recordBackupCleanupFailed(o)
				return result, cleanupUnconfirmed()
			}
			return result, fail("restart_failed", "已回滚配置，但原服务启动失败")
		}
		result.Restarted = true
	}
	return result, fail("restore_failed", "恢复失败，已回滚至原配置")
}
