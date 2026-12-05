package backup

import (
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/fetch"
)

type RemoteSnapshot struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modified_at,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
}

type WebDAVClient struct {
	cfg           WebDAVConfig
	base          *url.URL
	direct, proxy *http.Client
}

func webdavFailed() *Error { return failure("webdav_failed", "WebDAV 请求失败", 502) }
func rejectRedirect() *Error {
	return failure("webdav_redirect_rejected", "拒绝不安全的 WebDAV 重定向", 502)
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "http":
			return "80"
		case "https":
			return "443"
		}
		return ""
	}
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if req.URL.User != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || len(via) > 10 || (via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http") {
		return rejectRedirect()
	}
	// MKCOL 的 301 由调用方只读确认，绝不让标准库把写入转成 GET 或将文件重传给其他目标。
	if via[0].Method != "GET" {
		return http.ErrUseLastResponse
	}
	for _, prev := range via {
		if !sameOrigin(req.URL, prev.URL) {
			req.Header.Del("Authorization")
			break
		}
	}
	req.Header.Del("Referer")
	return nil
}

func davHTTP(proxy *url.URL) *http.Client {
	t := &http.Transport{
		DialContext:         fetch.DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 15 * time.Second, IdleConnTimeout: 30 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second, DisableCompression: true,
	}
	if proxy != nil {
		t.Proxy = http.ProxyURL(proxy)
		t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			if gateway(resp.StatusCode) {
				return errProxyGateway
			}
			if resp.StatusCode != 200 {
				return responseError(resp.StatusCode)
			}
			return nil
		}
	}
	return &http.Client{Transport: t, CheckRedirect: checkRedirect, Timeout: 3 * time.Minute}
}

func NewWebDAVClient(cfg WebDAVConfig, proxyURL string) (*WebDAVClient, error) {
	if cfg.ProxyMode == "" {
		cfg.ProxyMode = "auto"
	}
	probe := DefaultConfig()
	probe.WebDAV.URL = cfg.URL
	if _, err := NormalizeAndValidate(probe); err != nil || strings.TrimSpace(cfg.URL) == "" {
		return nil, failure("webdav_not_configured", "未配置有效的 WebDAV 地址", 400)
	}
	normalized, err := NormalizeAndValidate(Config{cfg})
	if err != nil {
		return nil, err
	}
	cfg = normalized.WebDAV
	base, _ := url.Parse(cfg.URL)
	if base.Path == "" {
		base.Path = "/"
	}
	client := &WebDAVClient{cfg: cfg, base: base, direct: davHTTP(nil)}
	if cfg.ProxyMode != "never" && proxyURL != "" {
		p, err := url.Parse(proxyURL)
		if err != nil || p.Hostname() == "" || (p.Scheme != "http" && p.Scheme != "https" && p.Scheme != "socks5" && p.Scheme != "socks5h") {
			return nil, webdavFailed()
		}
		client.proxy = davHTTP(p)
	}
	if cfg.ProxyMode == "always" && client.proxy == nil {
		return nil, webdavFailed()
	}
	return client, nil
}

func (c *WebDAVClient) Close() {
	if c == nil {
		return
	}
	if c.direct != nil {
		c.direct.CloseIdleConnections()
	}
	if c.proxy != nil {
		c.proxy.CloseIdleConnections()
	}
}

func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

func (c *WebDAVClient) target(directory, filename string) *url.URL {
	var parts []string
	for segment := range strings.SplitSeq(directory, "/") {
		if segment != "" {
			// JoinPath 接收已转义的片段；直接传入字面 % 可能使整个子路径丢失。
			parts = append(parts, url.PathEscape(segment))
		}
	}
	if filename != "" {
		parts = append(parts, filename)
	}
	u := c.base.JoinPath(parts...)
	if filename == "" && !strings.HasSuffix(u.EscapedPath(), "/") {
		u.Path += "/"
		if u.RawPath != "" {
			u.RawPath += "/"
		}
	}
	return u
}

func gateway(status int) bool { return status == 502 || status == 503 || status == 504 }
func responseError(status int) *Error {
	switch {
	case status == 401 || status == 403:
		return failure("webdav_auth_failed", "WebDAV 认证失败或权限不足", 502)
	case status == 404:
		return failure("remote_not_found", "WebDAV 资源不存在", 404)
	case status >= 300 && status < 400:
		return rejectRedirect()
	default:
		e := webdavFailed()
		e.Data = map[string]int{"remote_status": status}
		return e
	}
}

type requestBody struct {
	open   func() (io.ReadCloser, error)
	length int64
	mime   string
}

func (c *WebDAVClient) do(ctx context.Context, method string, u *url.URL, depth string, body *requestBody) (*http.Response, error) {
	send := func(client *http.Client) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, webdavFailed()
		}
		if body != nil {
			req.Body, err = body.open()
			if err != nil {
				return nil, failure("invalid", "无法打开 WebDAV 请求正文", 400)
			}
			req.GetBody = body.open
			req.ContentLength = body.length
			req.Header.Set("Content-Type", body.mime)
		}
		if depth != "" {
			req.Header.Set("Depth", depth)
		}
		if c.cfg.Username != "" || c.cfg.Password != "" {
			req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
		}
		return client.Do(req)
	}
	client := c.direct
	if c.proxy != nil {
		client = c.proxy
	}
	resp, err := send(client)
	if ctx.Err() != nil {
		drainAndClose(resp)
		return nil, ctx.Err()
	}
	if v, ok := errors.AsType[*Error](err); ok {
		drainAndClose(resp)
		return nil, v
	}
	if c.cfg.ProxyMode == "auto" && c.proxy != nil && ((err != nil && retryableTransport(err)) || (resp != nil && gateway(resp.StatusCode))) {
		drainAndClose(resp)
		resp, err = send(c.direct)
	}
	if err != nil {
		drainAndClose(resp)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if v, ok := errors.AsType[*Error](err); ok {
			return nil, v
		}
		return nil, webdavFailed()
	}
	return resp, nil
}

var errProxyGateway = errors.New("WebDAV 代理网关暂时不可用")

func retryableTransport(err error) bool {
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		err = wrapped.Err
	}
	if _, badCert := errors.AsType[*tls.CertificateVerificationError](err); badCert {
		return false
	}
	_, network := errors.AsType[net.Error](err)
	return network || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errProxyGateway)
}

const propQuery = `<?xml version="1.0" encoding="utf-8"?><propfind xmlns="DAV:"><prop><resourcetype/><getcontentlength/><getlastmodified/></prop></propfind>`

func (c *WebDAVClient) find(ctx context.Context, directory, depth string) (*http.Response, error) {
	b := requestBody{func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(propQuery)), nil }, int64(len(propQuery)), "application/xml; charset=utf-8"}
	return c.do(ctx, "PROPFIND", c.target(directory, ""), depth, &b)
}

func (c *WebDAVClient) probe(ctx context.Context, directory string) error {
	resp, err := c.find(ctx, directory, "0")
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case http.StatusMultiStatus:
		_, err := multistatus(resp.Body)
		return err
	case http.StatusOK:
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
			return webdavFailed()
		}
		return nil
	default:
		return responseError(resp.StatusCode)
	}
}

func (c *WebDAVClient) Test(ctx context.Context) error {
	err := c.probe(ctx, c.cfg.Directory)
	if v, ok := errors.AsType[*Error](err); ok && c.cfg.Directory != "" {
		data, _ := v.Data.(map[string]int)
		if v.Code == "backup.remote_not_found" || (v.Code == "backup.webdav_failed" && data["remote_status"] == http.StatusConflict) {
			return c.probe(ctx, "")
		}
	}
	return err
}

type davProp struct {
	Collection *struct{} `xml:"resourcetype>collection"`
	Size       string    `xml:"getcontentlength"`
	Modified   string    `xml:"getlastmodified"`
}

type davEntry struct {
	Href     string `xml:"href"`
	PropStat []struct {
		Status string  `xml:"status"`
		Prop   davProp `xml:"prop"`
	} `xml:"propstat"`
}

func (e davEntry) props() (davProp, bool) {
	var p davProp
	var ok bool
	for _, s := range e.PropStat {
		if s.Status != "" {
			parts := strings.Fields(s.Status)
			if len(parts) < 2 || parts[1] != "200" {
				continue
			}
		}
		ok = true
		if s.Prop.Collection != nil {
			p.Collection = s.Prop.Collection
		}
		if s.Prop.Size != "" {
			p.Size = s.Prop.Size
		}
		if s.Prop.Modified != "" {
			p.Modified = s.Prop.Modified
		}
	}
	return p, ok
}

func multistatus(r io.Reader) ([]davEntry, error) {
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(b) > limit {
		return nil, webdavFailed()
	}
	var doc struct {
		XMLName xml.Name   `xml:"multistatus"`
		Entries []davEntry `xml:"response"`
	}
	if err = xml.Unmarshal(b, &doc); err != nil {
		return nil, webdavFailed()
	}
	return doc.Entries, nil
}

func resourcePath(base *url.URL, href string) (string, bool) {
	u, err := base.Parse(strings.TrimSpace(href))
	if err != nil || u.User != nil || !sameOrigin(u, base) || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return u.Path, true
}

func (c *WebDAVClient) existingCollection(ctx context.Context, dir string) error {
	resp, err := c.find(ctx, dir, "0")
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	if resp.StatusCode != 207 && resp.StatusCode != 200 {
		return responseError(resp.StatusCode)
	}
	entries, err := multistatus(resp.Body)
	if err != nil {
		return err
	}
	u := c.target(dir, "")
	for _, entry := range entries {
		p, ok := entry.props()
		href, same := resourcePath(u, entry.Href)
		if ok && same && p.Collection != nil && strings.TrimRight(href, "/") == strings.TrimRight(u.Path, "/") {
			return nil
		}
	}
	return webdavFailed()
}

func (c *WebDAVClient) EnsureDirectory(ctx context.Context) error {
	dir := ""
	for part := range strings.SplitSeq(c.cfg.Directory, "/") {
		if part == "" {
			continue
		}
		dir = path.Join(dir, part)
		resp, err := c.do(ctx, "MKCOL", c.target(dir, ""), "", nil)
		if err != nil {
			return err
		}
		drainAndClose(resp)
		switch resp.StatusCode {
		case 200, 201, 204, 405:
			continue
		case 301, 409:
			if err = c.existingCollection(ctx, dir); err != nil {
				return err
			}
		default:
			return responseError(resp.StatusCode)
		}
	}
	return nil
}

func (c *WebDAVClient) List(ctx context.Context) ([]RemoteSnapshot, error) {
	resp, err := c.find(ctx, c.cfg.Directory, "1")
	if err != nil {
		return nil, err
	}
	list := []RemoteSnapshot{}
	if resp.StatusCode == http.StatusConflict && c.cfg.Directory != "" {
		drainAndClose(resp)
		if probeErr := c.probe(ctx, ""); probeErr != nil {
			return nil, probeErr
		}
		return list, nil
	}
	defer drainAndClose(resp)
	if resp.StatusCode == http.StatusNotFound && c.cfg.Directory != "" {
		return list, nil
	}
	if resp.StatusCode != 207 && resp.StatusCode != 200 {
		return nil, responseError(resp.StatusCode)
	}
	entries, err := multistatus(resp.Body)
	if err != nil {
		return nil, err
	}
	base := c.target(c.cfg.Directory, "")
	seen := map[string]bool{}
	for _, e := range entries {
		href, ok := resourcePath(base, e.Href)
		if !ok || strings.HasSuffix(href, "/") || path.Dir(href) != path.Clean(base.Path) {
			continue
		}
		name := path.Base(href)
		p, ok := e.props()
		if !ok || p.Collection != nil || !IsSnapshotFilename(name) || seen[name] {
			continue
		}
		seen[name] = true
		s := RemoteSnapshot{Name: name}
		if n, err := strconv.ParseInt(strings.TrimSpace(p.Size), 10, 64); err == nil && n >= 0 {
			s.Size = n
		}
		if d, err := http.ParseTime(p.Modified); err == nil {
			s.ModifiedAt = d.UTC().Format(time.RFC3339)
		}
		if d, err := time.Parse(snapshotLayout, strings.TrimSuffix(strings.TrimPrefix(name, "netproxy-backup-"), ".zip")); err == nil {
			s.CreatedAt = d.UTC().Format(time.RFC3339)
		}
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b RemoteSnapshot) int {
		if cmp := strings.Compare(b.CreatedAt, a.CreatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(b.Name, a.Name)
	})
	return list, nil
}

func validFilename(name string) error {
	if !IsSnapshotFilename(name) {
		return failure("invalid", "快照文件名无效", 400)
	}
	return nil
}

func (c *WebDAVClient) Upload(ctx context.Context, name, sourcePath string) error {
	if err := validFilename(name); err != nil {
		return err
	}
	f, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return failure("invalid", "快照来源不是普通文件", 400)
	}
	if err = c.EnsureDirectory(ctx); err != nil {
		return err
	}
	// 回退或重传必须使用同一 inode 的独立读取位置，而不是按路径重新打开可能已替换的快照。
	body := requestBody{func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(f, 0, st.Size())), nil }, st.Size(), "application/zip"}
	resp, err := c.do(ctx, "PUT", c.target(c.cfg.Directory, name), "", &body)
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case 200, 201, 204:
		return nil
	}
	return responseError(resp.StatusCode)
}

func (c *WebDAVClient) Download(ctx context.Context, name, destPath string, maxBytes int64) (int64, error) {
	if err := validFilename(name); err != nil {
		return 0, err
	}
	if maxBytes < 0 {
		return 0, failure("invalid", "下载大小限制无效", 400)
	}
	resp, err := c.do(ctx, "GET", c.target(c.cfg.Directory, name), "", nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, responseError(resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return 0, tooLarge()
	}
	f, err := os.CreateTemp(filepath.Dir(destPath), ".snapshot-*.tmp")
	if err != nil {
		return 0, err
	}
	tmp := f.Name()
	defer func() { _ = f.Close(); _ = os.Remove(tmp) }()
	n, err := io.Copy(f, io.LimitReader(resp.Body, min(maxBytes, math.MaxInt64-1)+1))
	if n > maxBytes {
		return 0, tooLarge()
	}
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, webdavFailed()
	}
	if err = f.Close(); err != nil {
		return 0, err
	}
	if err = os.Rename(tmp, destPath); err != nil {
		return 0, err
	}
	return n, nil
}

func (c *WebDAVClient) Delete(ctx context.Context, name string) error {
	if err := validFilename(name); err != nil {
		return err
	}
	resp, err := c.do(ctx, "DELETE", c.target(c.cfg.Directory, name), "", nil)
	if err != nil {
		return err
	}
	defer drainAndClose(resp)
	switch resp.StatusCode {
	case 200, 202, 204:
		return nil
	}
	return responseError(resp.StatusCode)
}

func (c *WebDAVClient) Prune(ctx context.Context, maxSnapshots int) ([]string, error) {
	if maxSnapshots <= 0 {
		return nil, nil
	}
	list, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, s := range list[min(maxSnapshots, len(list)):] {
		if err = ctx.Err(); err != nil {
			return removed, errors.Join(append(errs, err)...)
		}
		if err = c.Delete(ctx, s.Name); err != nil {
			if v, ok := errors.AsType[*Error](err); !ok || v.Code != "backup.remote_not_found" {
				errs = append(errs, err)
			}
			continue
		}
		removed = append(removed, s.Name)
	}
	return removed, errors.Join(errs...)
}
