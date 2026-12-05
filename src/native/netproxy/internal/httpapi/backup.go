package httpapi

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/contract"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/module"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
)

const backupNetworkTimeout = 90 * time.Second
const backupTransactionTimeout = 3 * time.Minute

func (s *Server) registerBackup() {
	const prefix = "/api/v1/backup"
	s.route("GET "+prefix+"/config", resourceReadTimeout, false, s.readBackupConfig)
	s.route("PUT "+prefix+"/config", resourceWriteTimeout, false, s.saveBackupConfig)
	s.registerRoute("POST "+prefix+"/test", backupNetworkTimeout, true, false, s.testBackup)
	s.mux.HandleFunc("GET "+prefix+"/export", s.exportBackup)
	s.registerRoute("POST "+prefix+"/preview", backupTransactionTimeout, true, false, s.previewBackup)
	s.route("POST "+prefix+"/import", backupTransactionTimeout, true, s.importBackup)
	s.route("POST "+prefix+"/remote/push", backupTransactionTimeout, true, s.pushBackup)
	s.route("GET "+prefix+"/remote/list", time.Minute, true, s.listBackup)
	s.route("POST "+prefix+"/remote/pull", backupTransactionTimeout, true, s.pullBackup)
	s.route("DELETE "+prefix+"/remote/{name}", time.Minute, true, s.deleteBackup)
}

func (s *Server) readBackupConfig(ctx context.Context, r *http.Request) (contract.Result, error) {
	if e := resourceEmptyRequest(r); e != nil {
		return contract.Result{}, e
	}
	data, e := module.ReadBackupConfig(ctx, s.options)
	return contract.Success("backup.config", "备份设置", data), e
}

func backupPatch(r *http.Request) (*backup.ConfigPatch, error) {
	var raw jsontext.Value
	if err := decodeBackupRequest(r, &raw); err != nil {
		return nil, err
	}
	p, err := backup.ParseConfigPatch(raw)
	return &p, err
}

func (s *Server) saveBackupConfig(ctx context.Context, r *http.Request) (contract.Result, error) {
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	p, err := backupPatch(r)
	if err != nil {
		return contract.Result{}, err
	}
	data, err := module.SaveBackupConfig(ctx, s.options, *p)
	return contract.Success("backup.config_saved", "备份设置已保存", data), err
}

func backupTooLarge() error {
	return &contract.Error{Code: "api.body_too_large", Message: "请求正文超出大小限制", HTTPStatus: http.StatusRequestEntityTooLarge}
}

func backupHasBody(r *http.Request) (bool, error) {
	if r.ContentLength > bodyLimit {
		return false, backupTooLarge()
	}
	if r.Body == nil || r.Body == http.NoBody {
		return false, nil
	}
	if r.ContentLength > 0 {
		return true, nil
	}
	b := bufio.NewReader(r.Body)
	_, e := b.Peek(1)
	if e == io.EOF {
		return false, nil
	}
	if e != nil {
		return false, invalid("请求正文读取失败")
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{b, r.Body}
	return true, nil
}

func (s *Server) testBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	present, err := backupHasBody(r)
	if err != nil {
		return contract.Result{}, err
	}
	var patch *backup.ConfigPatch
	if present {
		patch, err = backupPatch(r)
		if err != nil {
			return contract.Result{}, err
		}
	}
	data, err := module.TestBackupWebDAV(ctx, s.options, patch)
	return contract.Success("backup.tested", "WebDAV 连接成功", data), err
}

func backupQuerySections(r *http.Request) ([]string, error) {
	q, e := resourceQuery(r, "sections")
	if e != nil {
		return nil, e
	}
	if !q.Has("sections") {
		return nil, nil
	}
	return backup.NormalizeSections(strings.Split(q.Get("sections"), ","))
}

func (s *Server) backupTemp() (*os.File, error) {
	dir := paths.New(s.options.ModuleDir).APITempDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "backup-*.zip")
}

func (s *Server) exportBackup(w http.ResponseWriter, r *http.Request) {
	sections, err := backupQuerySections(r)
	if err != nil {
		s.fail(w, r.Context(), err)
		return
	}
	if err = backupEmptyBody(r); err != nil {
		s.fail(w, r.Context(), err)
		return
	}
	select {
	case s.expensive <- struct{}{}:
		defer func() { <-s.expensive }()
	default:
		s.fail(w, r.Context(), busy())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), backupTransactionTimeout)
	defer cancel()
	f, err := s.backupTemp()
	if err != nil {
		s.fail(w, ctx, err)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	var info os.FileInfo
	_, err = module.ExportBackup(ctx, s.options, sections, f)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil {
		info, err = f.Stat()
	}
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		s.fail(w, ctx, err)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, backup.SnapshotFilename(time.Now())))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	_, _ = io.Copy(contextWriter{ctx, w}, f)
}

func backupEmptyBody(r *http.Request) error {
	present, err := backupHasBody(r)
	if err != nil {
		return err
	}
	if present {
		return invalid("请求不得包含正文")
	}
	return nil
}

func backupMedia(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
}

func decodeBackupRequest(r *http.Request, target any) error {
	r.Header.Set("Content-Type", backupMedia(r))
	return decodeRequest(r, target)
}

func (s *Server) readZipUpload(r *http.Request, limit int64) (string, error) {
	if r.ContentLength > limit {
		return "", backupTooLarge()
	}
	media := backupMedia(r)
	if media != "application/zip" && media != "application/octet-stream" {
		return "", invalid("请求正文必须为 ZIP 归档")
	}
	f, err := s.backupTemp()
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, limit+1))
	err = errors.Join(err, f.Close())
	if n > limit {
		err = backupTooLarge()
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (s *Server) previewBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	var data backup.Preview
	var err error
	if backupMedia(r) == "application/json" {
		var q struct {
			Remote string `json:"remote"`
		}
		if err = decodeBackupRequest(r, &q); err == nil {
			data, err = module.PreviewBackupRemote(ctx, s.options, q.Remote)
		}
	} else {
		file, e := s.readZipUpload(r, bodyLimit)
		if e != nil {
			return contract.Result{}, e
		}
		defer os.Remove(file)
		data, err = module.PreviewBackupLocal(ctx, s.options, file)
	}
	return contract.Success("backup.previewed", "备份预览", data), err
}

func (s *Server) importBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	sections, e := backupQuerySections(r)
	if e != nil {
		return contract.Result{}, e
	}
	file, e := s.readZipUpload(r, bodyLimit)
	if e != nil {
		return contract.Result{}, e
	}
	defer os.Remove(file)
	data, e := module.RestoreBackupFile(ctx, s.options, file, sections)
	return contract.Success("backup.imported", "备份已恢复", data), e
}

func (s *Server) pushBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	present, err := backupHasBody(r)
	if err != nil {
		return contract.Result{}, err
	}
	var q struct {
		Sections []string `json:"sections"`
	}
	if present {
		if err = decodeBackupRequest(r, &q); err != nil {
			return contract.Result{}, err
		}
	}
	data, err := module.PushBackupWebDAV(ctx, s.options, q.Sections)
	return contract.Success("backup.pushed", "备份已上传", data), err
}

func (s *Server) listBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	if err := resourceEmptyRequest(r); err != nil {
		return contract.Result{}, err
	}
	rows, e := module.ListBackupWebDAV(ctx, s.options)
	return contract.Success("backup.list", "远端快照", map[string]any{"snapshots": rows}), e
}

func (s *Server) pullBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	var q struct {
		Name     string   `json:"name"`
		Sections []string `json:"sections"`
	}
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	if err := decodeBackupRequest(r, &q); err != nil {
		return contract.Result{}, err
	}
	data, err := module.RestoreBackupRemote(ctx, s.options, q.Name, q.Sections)
	return contract.Success("backup.pulled", "远端备份已恢复", data), err
}

func (s *Server) deleteBackup(ctx context.Context, r *http.Request) (contract.Result, error) {
	if _, err := resourceQuery(r); err != nil {
		return contract.Result{}, err
	}
	present, err := backupHasBody(r)
	if err != nil {
		return contract.Result{}, err
	}
	if present {
		return contract.Result{}, invalid("删除请求不得包含正文")
	}
	name := r.PathValue("name")
	err = module.DeleteBackupWebDAV(ctx, s.options, name)
	return contract.Success("backup.deleted", "快照已删除", map[string]string{"name": name}), err
}
