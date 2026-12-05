package httpapi

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/catalog"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/module"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
)

func backupServer(t *testing.T) *Server {
	t.Helper()
	s := resourceFixture(t)
	resourceWriteFile(t, paths.SingBoxConfig(s.options.SingBoxDir), `{"route":{"auto_detect_interface":true},"experimental":{"clash_api":{"default_mode":"Rule"}}}`)
	resourceWriteFile(t, filepath.Join(paths.SingBoxRulesDir(s.options.SingBoxDir), "local", "fixture.json"), `{"version":1,"rules":[]}`)
	s.options.SingBoxPath = filepath.Join(s.options.ModuleDir, "check")
	resourceWriteFile(t, s.options.SingBoxPath, "#!/bin/sh\n[ \"$1\" = check ]\n")
	if err := os.Chmod(s.options.SingBoxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	return s
}

func backupRequest(s *Server, method, target, media string, payload []byte, unknown bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/v1/backup/"+target, bytes.NewReader(payload))
	r.Host = s.config.Listen
	r.Header.Set("Authorization", "Bearer "+s.config.Secret)
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	if unknown {
		r.ContentLength = -1
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestBackupHTTPRoundTripAndLimits(t *testing.T) {
	s := backupServer(t)
	get := backupRequest(s, "GET", "export?sections=module,rules", "", nil, false)
	if get.Code != 200 || get.Header().Get("Content-Type") != "application/zip" || !strings.Contains(get.Header().Get("Content-Disposition"), "netproxy-backup-") {
		t.Fatal(get.Code, get.Body.String())
	}
	payload := get.Body.Bytes()
	if got := get.Result().Header.Get("Content-Length"); got != fmt.Sprint(len(payload)) {
		t.Fatalf("Content-Length = %q，实际归档 %d 字节", got, len(payload))
	}
	for _, action := range []string{"preview", "import?sections=module"} {
		w := backupRequest(s, "POST", action, "Application/Zip", payload, true)
		if w.Code != 200 {
			t.Fatal(action, w.Body.String())
		}
		for _, unknown := range []bool{false, true} {
			w = backupRequest(s, "POST", action, "application/zip", make([]byte, bodyLimit+1), unknown)
			if w.Code != 413 || !strings.Contains(w.Body.String(), "api.body_too_large") {
				t.Fatal(action, unknown, w.Code, w.Body.String())
			}
		}
	}
	entries, err := os.ReadDir(paths.New(s.options.ModuleDir).APITempDir())
	if err != nil || len(entries) != 0 {
		t.Fatal("临时归档未清理", entries, err)
	}
	for _, tc := range []struct {
		method, origin, token string
		status                int
	}{{"GET", "", "", 401}, {"GET", "https://other.invalid", s.config.Secret, 403}, {"HEAD", "", s.config.Secret, 405}} {
		r := httptest.NewRequest(tc.method, "/api/v1/backup/export", nil)
		r.Host = s.config.Listen
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc, w.Code)
		}
	}
	for _, v := range []string{`{"webdav":{"password":null}}`, `{"webdav":{"path":"x"}}`, `{"webdav":{},"webdav":{}}`} {
		w := backupRequest(s, "PUT", "config", "application/json", []byte(v), false)
		if w.Code != 400 {
			t.Fatal(v, w.Code)
		}
	}
	s.options.SingBoxPath = "/absent-test-singbox"
	w := backupRequest(s, "POST", "import", "application/octet-stream", payload, false)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "backup.validation_failed") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestBackupCatalogSwapRetainsSubscriptionWatch(t *testing.T) {
	h, _, client := runningWatcherHub(t)
	root := h.server.options.CatalogRoot
	group := filepath.Join(root, "subscription-test")
	staging := filepath.Join(root, ".backup-restore-sim")
	next := filepath.Join(staging, "next")
	if err := os.CopyFS(next, os.DirFS(group)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(next, "meta.json")
	meta, err := catalog.LoadMetadataLocked(path, "subscription-test")
	if err != nil {
		t.Fatal(err)
	}
	meta.Name = "REPLACED_GROUP"
	if err = catalog.SaveMetadataAtomicLocked(path, meta); err != nil {
		t.Fatal(err)
	}
	waitSnapshot := func(name string) {
		t.Helper()
		timeout := time.NewTimer(5 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case event := <-client.messages:
				if event.name == "subscriptions" && bytes.Contains(event.content, []byte(name)) {
					return
				}
			case <-h.done:
				t.Fatal("监听意外结束", name)
			case <-timeout.C:
				t.Fatal("未收到订阅快照", name)
			}
		}
	}
	if err = os.Rename(group, filepath.Join(staging, "old")); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(next, group); err != nil {
		t.Fatal(err)
	}
	// 快照在目录重新核对后发布；此时旧 inode 仍存在，不能依赖它被删除才重新监听。
	waitSnapshot(meta.Name)
	if err = os.RemoveAll(staging); err != nil {
		t.Fatal(err)
	}
	renameWatcherFixture(t, root, "NEW_INODE_EDIT")
	waitSnapshot("NEW_INODE_EDIT")
}

func TestBackupHTTPRemoteOperations(t *testing.T) {
	s := backupServer(t)
	var mu sync.Mutex
	failPrune := false
	const old = "netproxy-backup-20000101-000000.zip"
	files := map[string][]byte{old: {1}}
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if user, pw, ok := r.BasicAuth(); !ok || pw != "fixture-pass" || user != "user" {
			w.WriteHeader(401)
			return
		}
		name := path.Base(r.URL.Path)
		switch r.Method {
		case "PROPFIND":
			if failPrune {
				w.WriteHeader(502)
				return
			}
			w.WriteHeader(207)
			fmt.Fprint(w, "<multistatus>")
			for key, data := range files {
				fmt.Fprintf(w, "<response><href>/dav/%s</href><propstat><prop><getcontentlength>%d</getcontentlength></prop></propstat></response>", key, len(data))
			}
			fmt.Fprint(w, "</multistatus>")
		case "PUT":
			files[name], _ = io.ReadAll(r.Body)
			w.WriteHeader(201)
		case "GET":
			if b, ok := files[name]; ok {
				w.Write(b)
			} else {
				w.WriteHeader(404)
			}
		case "DELETE":
			if _, ok := files[name]; !ok {
				w.WriteHeader(404)
				return
			}
			delete(files, name)
			w.WriteHeader(204)
		default:
			w.WriteHeader(405)
		}
	}))
	defer dav.Close()
	call := func(method, target, body, code string) resourceResponse {
		t.Helper()
		w, res := resourceRequest(t, s, method, "/api/v1/backup/"+target, body)
		if w.Code != 200 || res.Code != code || strings.Contains(w.Body.String(), "fixture-pass") {
			t.Fatal(target, w.Code, res)
		}
		return res
	}
	settings := fmt.Sprintf(`{"webdav":{"url":%q,"username":"user","password":"fixture-pass","proxy_mode":"never","max_snapshots":1}}`, dav.URL+"/dav")
	call("POST", "test", settings, "backup.tested")
	before := call("GET", "config", "", "backup.config")
	if strings.Contains(string(before.Data), dav.URL) {
		t.Fatal("测试草稿已写盘")
	}
	call("PUT", "config", settings, "backup.config_saved")
	call("POST", "test", "", "backup.tested")
	pushed := call("POST", "remote/push", `{"sections":["module"]}`, "backup.pushed")
	var pushedData module.BackupPushResult
	if err := json.Unmarshal(pushed.Data, &pushedData); err != nil || !backup.IsSnapshotFilename(pushedData.Filename) || len(pushedData.Pruned) != 1 || pushedData.Pruned[0] != old {
		t.Fatal(pushedData, err)
	}
	rows := call("GET", "remote/list", "", "backup.list")
	if !strings.Contains(string(rows.Data), pushedData.Filename) || strings.Contains(string(rows.Data), old) {
		t.Fatal(string(rows.Data))
	}
	wPreview := backupRequest(s, "POST", "preview", "Application/JSON; charset=utf-8", []byte(fmt.Sprintf(`{"remote":%q}`, pushedData.Filename)), false)
	if wPreview.Code != 200 || !strings.Contains(wPreview.Body.String(), "backup.previewed") {
		t.Fatal(wPreview.Code, wPreview.Body.String())
	}
	call("POST", "remote/pull", fmt.Sprintf(`{"name":%q}`, pushedData.Filename), "backup.pulled")
	call("DELETE", "remote/"+pushedData.Filename, "", "backup.deleted")
	w, _ := resourceRequest(t, s, "POST", "/api/v1/backup/remote/pull", fmt.Sprintf(`{"name":%q}`, pushedData.Filename))
	if w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	empty := call("GET", "remote/list", "", "backup.list")
	if !strings.Contains(string(empty.Data), `"snapshots":[]`) {
		t.Fatalf("空目录响应：%s", empty.Data)
	}
	noPrune := call("POST", "remote/push", `{"sections":["module"]}`, "backup.pushed")
	if !strings.Contains(string(noPrune.Data), `"pruned":[]`) || !strings.Contains(string(noPrune.Data), `"warnings":[]`) {
		t.Fatalf("无清理无警告时的响应：%s", noPrune.Data)
	}
	mu.Lock()
	failPrune = true
	mu.Unlock()
	warning := call("POST", "remote/push", "", "backup.pushed")
	if err := json.Unmarshal(warning.Data, &pushedData); err != nil || len(pushedData.Warnings) != 1 {
		t.Fatal("清理失败须以警告返回", pushedData, err)
	}
}
