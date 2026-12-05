package backup

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const newest = "netproxy-backup-20260101-010000.zip"
const older = "netproxy-backup-20250101-010000.zip"
const oldest = "netproxy-backup-20240101-010000.zip"

func davClient(t *testing.T, raw, directory, mode, proxy string) *WebDAVClient {
	t.Helper()
	c, err := NewWebDAVClient(WebDAVConfig{URL: raw, Directory: directory, ProxyMode: mode, Username: "fixture", Password: "sample"}, proxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func davServer(t *testing.T, fn http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(fn)
	t.Cleanup(s.Close)
	return s
}

func TestWebDAVDirectoryEncodingRoundTrip(t *testing.T) {
	for _, directory := range []string{"我的备份/sub dir", "百分比%/字面%2F"} {
		t.Run(directory, func(t *testing.T) {
			dir := "/base/" + directory + "/"
			file := dir + newest
			escaped := func(raw string) string { return (&url.URL{Path: raw}).EscapedPath() }
			dirs := map[string]bool{"/base/": true}
			files := map[string]string{}
			server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
				p := r.URL.Path
				if r.RequestURI != escaped(p) {
					t.Errorf("请求路径 %q，期望 %q", r.RequestURI, escaped(p))
					http.Error(w, "path", 400)
					return
				}
				switch r.Method {
				case "MKCOL":
					if !strings.HasSuffix(p, "/") || !strings.HasPrefix(dir, p) {
						t.Errorf("目录 %q 不在预期层级 %q", p, dir)
						w.WriteHeader(400)
						return
					}
					if dirs[p] {
						w.WriteHeader(405)
						return
					}
					if !dirs[path.Dir(strings.TrimSuffix(p, "/"))+"/"] {
						w.WriteHeader(409)
						return
					}
					dirs[p] = true
					w.WriteHeader(201)
				case "PUT":
					if p != file || !dirs[dir] {
						t.Errorf("上传路径 %q，期望 %q", p, file)
						w.WriteHeader(404)
						return
					}
					b, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						w.WriteHeader(500)
						return
					}
					files[p] = string(b)
					w.WriteHeader(201)
				case "PROPFIND":
					if p != dir || !dirs[p] || r.Header.Get("Depth") != "1" {
						w.WriteHeader(404)
						return
					}
					w.WriteHeader(207)
					fmt.Fprint(w, `<multistatus xmlns="DAV:">`)
					for name := range files {
						fmt.Fprintf(w, `<response><href>%s</href><propstat><prop><resourcetype/></prop></propstat></response>`, escaped(name))
					}
					fmt.Fprint(w, `</multistatus>`)
				case "GET", "DELETE":
					content, ok := files[p]
					if !ok {
						w.WriteHeader(404)
						return
					}
					if r.Method == "GET" {
						io.WriteString(w, content)
						return
					}
					delete(files, p)
					w.WriteHeader(204)
				default:
					w.WriteHeader(405)
				}
			})
			c := davClient(t, server.URL+"/base", directory, "never", "")
			ctx := t.Context()
			if err := c.EnsureDirectory(ctx); err != nil {
				t.Fatal(err)
			}
			source, dest := filepath.Join(t.TempDir(), "source"), filepath.Join(t.TempDir(), "dest")
			put(t, source, "fixture")
			if err := c.Upload(ctx, newest, source); err != nil {
				t.Fatal(err)
			}
			list, err := c.List(ctx)
			if err != nil || len(list) != 1 || list[0].Name != newest {
				t.Fatalf("列表 = %v, %v", list, err)
			}
			if _, err = c.Download(ctx, list[0].Name, dest, 16); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(dest)
			if err != nil || string(b) != "fixture" {
				t.Fatalf("下载内容 = %q, %v", b, err)
			}
			if err = c.Delete(ctx, list[0].Name); err != nil {
				t.Fatal(err)
			}
			list, err = c.List(ctx)
			if err != nil || len(list) != 0 {
				t.Fatalf("删除后列表 = %v, %v", list, err)
			}
		})
	}
}

func TestWebDAVProbeAndEnsure(t *testing.T) {
	var calls []string
	server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "fixture" || p != "sample" {
			t.Error("请求缺少凭据")
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.Method {
		case "PROPFIND":
			if r.Header.Get("Depth") != "0" {
				t.Error(r.Header)
			}
			if r.URL.Path == "/base/a/b/" {
				w.WriteHeader(404)
			} else {
				w.WriteHeader(207)
				fmt.Fprint(w, `<multistatus xmlns="DAV:"><response><href>/base/a/</href><propstat><prop><resourcetype><collection/></resourcetype></prop></propstat></response></multistatus>`)
			}
		case "MKCOL":
			if r.URL.Path == "/base/a/" {
				w.WriteHeader(409)
			} else {
				w.WriteHeader(201)
			}
		default:
			t.Error(r.Method)
		}
	})
	c := davClient(t, server.URL+"/base", "a/b", "never", "")
	if err := c.Test(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDirectory(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := davClient(t, server.URL+"/base", "", "never", "").Test(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"PROPFIND /base/a/b/", "PROPFIND /base/", "MKCOL /base/a/", "PROPFIND /base/a/", "MKCOL /base/a/b/", "PROPFIND /base/"}) {
		t.Fatal(calls)
	}
}

func TestWebDAVListMissingDirectory(t *testing.T) {
	const directory = "netproxy/phone1"
	for _, tc := range []struct {
		name, directory, wantCode                 string
		listStatus, probeStatus, wantRemoteStatus int
	}{
		{name: "subdir conflict", directory: directory, listStatus: http.StatusConflict, probeStatus: http.StatusMultiStatus},
		{name: "root auth failure", directory: directory, listStatus: http.StatusConflict, probeStatus: http.StatusUnauthorized, wantCode: "backup.webdav_auth_failed"},
		{name: "root HTML error", directory: directory, listStatus: http.StatusConflict, probeStatus: http.StatusOK, wantCode: "backup.webdav_failed"},
		{name: "root conflict", listStatus: http.StatusConflict, wantCode: "backup.webdav_failed", wantRemoteStatus: http.StatusConflict},
		{name: "subdir not found", directory: directory, listStatus: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root = "/base/"
			listPath := root
			if tc.directory != "" {
				listPath += tc.directory + "/"
			}
			requests := []string{"PROPFIND " + listPath + " 1"}
			statuses := []int{tc.listStatus}
			if tc.probeStatus != 0 {
				requests = append(requests, "PROPFIND "+root+" 0")
				statuses = append(statuses, tc.probeStatus)
			}
			var hits atomic.Int32
			server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
				i := int(hits.Add(1)) - 1
				if got := r.Method + " " + r.URL.Path + " " + r.Header.Get("Depth"); i >= len(requests) || got != requests[i] {
					t.Errorf("意外的第 %d 次请求：%s", i+1, got)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				status := statuses[i]
				if status == http.StatusOK {
					w.Header().Set("Content-Type", "text/html")
				}
				w.WriteHeader(status)
				switch status {
				case http.StatusMultiStatus:
					fmt.Fprint(w, `<multistatus xmlns="DAV:"><response><href>/base/</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`)
				case http.StatusOK:
					fmt.Fprint(w, `<html>Not a WebDAV endpoint</html>`)
				}
			})
			c := davClient(t, server.URL+root, tc.directory, "never", "")
			list, err := c.List(t.Context())
			if tc.wantCode == "" {
				if err != nil || list == nil || len(list) != 0 {
					t.Errorf("List = %#v, %v，期望非 nil 空列表且无错误", list, err)
				}
			} else if e, ok := errors.AsType[*Error](err); !ok || e.Code != tc.wantCode || e.HTTPStatus != http.StatusBadGateway || list != nil {
				t.Errorf("List = %#v, %#v，期望 nil 列表和 %s (502)", list, err, tc.wantCode)
			} else if data, _ := e.Data.(map[string]int); data["remote_status"] != tc.wantRemoteStatus {
				t.Errorf("List 错误数据 = %#v，期望 remote_status 为 %d", e.Data, tc.wantRemoteStatus)
			}
			if got := int(hits.Load()); got != len(requests) {
				t.Errorf("请求次数 = %d，期望 %d", got, len(requests))
			}
		})
	}
}

func TestListAndPrune(t *testing.T) {
	var deleted []string
	server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			if r.Header.Get("Depth") != "1" {
				t.Error(r.Header)
			}
			w.WriteHeader(207)
			fmt.Fprint(w, `<D:multistatus xmlns:D="DAV:">`)
			for _, name := range []string{oldest, newest, newest, older, "not-a-snapshot", "else/" + oldest, "subdir/", "netproxy-backup-20230101-010000.zip"} {
				kind := ""
				if strings.HasPrefix(name, "netproxy-backup-2023") {
					kind = "<D:collection/>"
				}
				href := "/store/" + strings.Replace(name, "netproxy", "net%70roxy", 1)
				fmt.Fprintf(w, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype>%s</D:resourcetype><D:getcontentlength>42</D:getcontentlength><D:getlastmodified>Sun, 06 Nov 1994 08:49:37 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`, href, kind)
			}
			fmt.Fprint(w, `</D:multistatus>`)
		case "DELETE":
			n := strings.TrimPrefix(r.URL.Path, "/store/")
			deleted = append(deleted, n)
			if n == older {
				w.WriteHeader(404)
			} else {
				w.WriteHeader(204)
			}
		default:
			t.Error(r.Method)
		}
	})
	c := davClient(t, server.URL, "store", "never", "")
	list, err := c.List(t.Context())
	if err != nil || len(list) != 3 || list[0] != (RemoteSnapshot{newest, 42, "1994-11-06T08:49:37Z", "2026-01-01T01:00:00Z"}) {
		t.Fatal(list, err)
	}
	if v, err := c.Prune(t.Context(), 0); v != nil || err != nil {
		t.Fatal(v, err)
	}
	removed, err := c.Prune(t.Context(), 1)
	if err != nil || !slices.Equal(removed, []string{oldest}) || !slices.Equal(deleted, []string{older, oldest}) {
		t.Fatal(deleted, removed, err)
	}
}

func TestWebDAVTransfers(t *testing.T) {
	server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dir/" && r.URL.Path != "/dir/"+newest {
			t.Error(r.URL.Path)
		}
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(405)
		case "PUT":
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != "archive" || r.ContentLength != 7 || r.Header.Get("Content-Type") != "application/zip" {
				t.Error(string(b), err, r.Header)
			}
			w.WriteHeader(201)
		case "GET":
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "archive")
		case "DELETE":
			w.WriteHeader(404)
		default:
			t.Error(r.Method)
		}
	})
	c := davClient(t, server.URL, "dir", "never", "")
	dir := t.TempDir()
	source, dest := filepath.Join(dir, "source"), filepath.Join(dir, "dest")
	put(t, source, "archive")
	if err := c.Upload(t.Context(), newest, source); err != nil {
		t.Fatal(err)
	}
	put(t, dest, "old")
	_, err := c.Download(t.Context(), newest, dest, 3)
	wantCode(t, err, "backup.archive_too_large")
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "old" {
		t.Fatal(err)
	}
	n, err := c.Download(t.Context(), newest, dest, 7)
	if err != nil || n != 7 {
		t.Fatal(n, err)
	}
	b, err = os.ReadFile(dest)
	if err != nil || string(b) != "archive" {
		t.Fatal(err)
	}
	st, err := os.Stat(dest)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	wantCode(t, c.Delete(t.Context(), newest), "backup.remote_not_found")
	wantCode(t, c.Upload(t.Context(), "../bad", source), "backup.invalid")
	_, err = c.Download(t.Context(), "../bad", dest, 7)
	wantCode(t, err, "backup.invalid")
	wantCode(t, c.Delete(t.Context(), "../bad"), "backup.invalid")
}

func TestWebDAVProxyBoundaries(t *testing.T) {
	var directHits, proxyHits atomic.Int32
	source := filepath.Join(t.TempDir(), "source")
	put(t, source, "fixture")
	direct := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "fixture" {
			t.Error(string(b), err)
		}
		w.WriteHeader(201)
	})
	var status atomic.Int32
	proxy := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "fixture" {
			t.Error(string(b), err)
		}
		proxyHits.Add(1)
		w.WriteHeader(int(status.Load()))
	})
	for _, tc := range []struct {
		mode          string
		status        int
		direct, proxy int32
		code          string
	}{
		{"auto", 502, 1, 1, ""},
		{"auto", 503, 1, 1, ""},
		{"auto", 504, 1, 1, ""},
		{"always", 502, 0, 1, "backup.webdav_failed"},
		{"never", 401, 1, 0, ""},
		{"auto", 401, 0, 1, "backup.webdav_auth_failed"},
		{"auto", 403, 0, 1, "backup.webdav_auth_failed"},
		{"auto", 404, 0, 1, "backup.remote_not_found"},
		{"auto", 405, 0, 1, "backup.webdav_failed"},
		{"auto", 409, 0, 1, "backup.webdav_failed"},
	} {
		directHits.Store(0)
		proxyHits.Store(0)
		status.Store(int32(tc.status))
		c := davClient(t, direct.URL, "", tc.mode, proxy.URL)
		err := c.Upload(t.Context(), newest, source)
		if tc.code != "" {
			wantCode(t, err, tc.code)
		} else if err != nil {
			t.Fatal(err)
		}
		if directHits.Load() != tc.direct || proxyHits.Load() != tc.proxy {
			t.Fatal(tc, directHits.Load(), proxyHits.Load())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	directHits.Store(0)
	proxyHits.Store(0)
	err := davClient(t, direct.URL, "", "auto", proxy.URL).Upload(ctx, newest, source)
	if err != context.Canceled || directHits.Load() != 0 || proxyHits.Load() != 0 {
		t.Fatal(err)
	}
	_, err = NewWebDAVClient(WebDAVConfig{URL: direct.URL, ProxyMode: "always"}, "")
	wantCode(t, err, "backup.webdav_failed")
	_, err = NewWebDAVClient(WebDAVConfig{URL: "http://user:secret@localhost"}, "")
	wantCode(t, err, "backup.webdav_not_configured")
}

func TestWebDAVRedirects(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "zip")
	var hits atomic.Int32
	var first *httptest.Server
	next := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("跨域发生凭据泄漏")
		}
		http.Redirect(w, r, first.URL+"/final", 302)
	})
	first = davServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			if r.Header.Get("Authorization") != "" {
				t.Error("后续跳转恢复了凭据")
			}
			fmt.Fprint(w, "ok")
			return
		}
		http.Redirect(w, r, next.URL+"/next", 307)
	})
	c := davClient(t, first.URL, "", "never", "")
	if _, err := c.Download(t.Context(), newest, dest, 10); err != nil {
		t.Fatal(err)
	}
	wantCode(t, c.Upload(t.Context(), newest, dest), "backup.webdav_redirect_rejected")
	if hits.Load() != 1 {
		t.Fatal(hits.Load())
	}
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, next.URL, 302) }))
	defer secure.Close()
	c = davClient(t, secure.URL, "", "never", "")
	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())
	c.direct.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	_, err := c.Download(t.Context(), newest, dest, 10)
	wantCode(t, err, "backup.webdav_redirect_rejected")
	if hits.Load() != 1 {
		t.Fatal(hits.Load())
	}
}

func TestWebDAVMissingDirectoryAndAuth(t *testing.T) {
	var status atomic.Int32
	server := davServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(int(status.Load())) })
	status.Store(404)
	c := davClient(t, server.URL, "missing", "auto", "")
	list, err := c.List(t.Context())
	if err != nil || list == nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	_, err = c.Download(t.Context(), newest, filepath.Join(t.TempDir(), "file"), 100)
	wantCode(t, err, "backup.remote_not_found")
	for _, s := range []int32{401, 403} {
		status.Store(s)
		_, err = c.List(t.Context())
		wantCode(t, err, "backup.webdav_auth_failed")
		wantCode(t, c.Test(t.Context()), "backup.webdav_auth_failed")
	}
}

func TestWebDAVProbeResponses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		mime, body string
	}{
		{"html", 200, "Text/HTML; charset=utf-8", "<html/>"},
		{"invalid_xml", 207, "text/xml", "<html/>"},
		{"missing_tree", 409, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := davServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					if tc.status != 409 {
						t.Error("不应回退到根目录")
					}
					w.WriteHeader(207)
					fmt.Fprint(w, "<multistatus/>")
					return
				}
				w.Header().Set("Content-Type", tc.mime)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			err := davClient(t, server.URL, "child", "never", "").Test(t.Context())
			if tc.status == 409 {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				wantCode(t, err, "backup.webdav_failed")
			}
		})
	}
}

type davTransport struct {
	roundTrip  func(*http.Request) (*http.Response, error)
	idleCloses int
}

func (tr *davTransport) RoundTrip(r *http.Request) (*http.Response, error) { return tr.roundTrip(r) }
func (tr *davTransport) CloseIdleConnections()                             { tr.idleCloses++ }

type trackedDAVBody struct {
	io.Reader
	closed bool
}

func (b *trackedDAVBody) Close() error { b.closed = true; return nil }

func TestWebDAVCloseAndRejectedRedirect(t *testing.T) {
	(*WebDAVClient)(nil).Close()
	new(WebDAVClient).Close()
	c := davClient(t, "https://fixture.invalid", "", "auto", "http://proxy.invalid")
	body := &trackedDAVBody{Reader: strings.NewReader("redirect")}
	proxy := &davTransport{roundTrip: func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"http://fixture.invalid"}}, Body: body}, nil
	}}
	direct := &davTransport{}
	c.direct.Transport, c.proxy.Transport = direct, proxy
	_, err := c.do(t.Context(), "GET", c.base, "", nil)
	wantCode(t, err, "backup.webdav_redirect_rejected")
	c.Close()
	c.Close()
	if !body.closed || proxy.idleCloses != 2 || direct.idleCloses != 2 {
		t.Fatal(body.closed, proxy.idleCloses, direct.idleCloses)
	}
}

func TestWebDAVDefaultPorts(t *testing.T) {
	for _, tc := range []struct{ scheme, port string }{{"http", "80"}, {"https", "443"}} {
		t.Run(tc.scheme, func(t *testing.T) {
			origin := tc.scheme + "://fixture.invalid"
			c := davClient(t, origin+":"+tc.port, "", "never", "")
			c.direct.Transport = &davTransport{roundTrip: func(r *http.Request) (*http.Response, error) {
				h := make(http.Header)
				body := ""
				status := 200
				switch {
				case r.Method == "PROPFIND":
					body = "<multistatus><response><href>" + origin + "/" + newest + "</href><propstat><prop/></propstat></response></multistatus>"
					status = 207
				case r.URL.Path == "/final":
					if _, _, ok := r.BasicAuth(); !ok {
						t.Error("同源跳转丢失凭据")
					}
				default:
					status = 302
					h.Set("Location", origin+"/final")
				}
				return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
			}}
			list, err := c.List(t.Context())
			if err != nil || len(list) != 1 || list[0].Name != newest {
				t.Fatal(list, err)
			}
			if _, err = c.Download(t.Context(), newest, filepath.Join(t.TempDir(), "out"), 16); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProxyDialFailureAndRedirectDoNotShareFallback(t *testing.T) {
	var directHits atomic.Int32
	direct := davServer(t, func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.WriteHeader(207)
		fmt.Fprint(w, "<multistatus/>")
	})
	deadProxy := httptest.NewServer(http.NotFoundHandler())
	deadProxy.Close()
	c := davClient(t, direct.URL, "", "auto", deadProxy.URL)
	if err := c.Test(t.Context()); err != nil || directHits.Load() != 1 {
		t.Fatal(err, directHits.Load())
	}
	redirect := davServer(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "file:///invalid", 302) })
	c = davClient(t, direct.URL, "", "auto", redirect.URL)
	wantCode(t, c.Test(t.Context()), "backup.webdav_redirect_rejected")
	if directHits.Load() != 1 {
		t.Fatal("拒绝重定向后不应直连")
	}
}
