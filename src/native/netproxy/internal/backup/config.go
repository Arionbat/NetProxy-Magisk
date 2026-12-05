package backup

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/provider"
)

const MaxWebDAVSnapshots = 10

type Config struct {
	WebDAV WebDAVConfig `json:"webdav"`
}

type WebDAVConfig struct {
	URL          string `json:"url"`
	Directory    string `json:"directory"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	ProxyMode    string `json:"proxy_mode"`
	MaxSnapshots int    `json:"max_snapshots"`
}

type PublicConfig struct {
	WebDAV PublicWebDAVConfig `json:"webdav"`
}

type PublicWebDAVConfig struct {
	URL           string `json:"url"`
	Directory     string `json:"directory"`
	Username      string `json:"username"`
	HasPassword   bool   `json:"has_password"`
	PlaintextHTTP bool   `json:"plaintext_http"`
	Configured    bool   `json:"configured"`
	ProxyMode     string `json:"proxy_mode"`
	MaxSnapshots  int    `json:"max_snapshots"`
}

type ConfigPatch struct {
	WebDAV *WebDAVPatch `json:"webdav"`
}

type WebDAVPatch struct {
	URL           *string `json:"url"`
	Directory     *string `json:"directory"`
	Username      *string `json:"username"`
	Password      *string `json:"password"`
	ClearPassword bool    `json:"clear_password,omitempty"`
	ProxyMode     *string `json:"proxy_mode"`
	MaxSnapshots  *int    `json:"max_snapshots"`
}

func DefaultConfig() Config { return Config{WebDAV: WebDAVConfig{ProxyMode: "auto"}} }

func (cfg Config) Public() PublicConfig {
	w := cfg.WebDAV
	return PublicConfig{WebDAV: PublicWebDAVConfig{
		URL: w.URL, Directory: w.Directory, Username: w.Username,
		HasPassword: w.Password != "", PlaintextHTTP: strings.HasPrefix(w.URL, "http://"),
		Configured: w.URL != "", ProxyMode: w.ProxyMode, MaxSnapshots: w.MaxSnapshots,
	}}
}

// decodeStrict 不暴露 JSON 错误中的原始输入；该输入可能包含凭据。
func decodeStrict(content []byte, target any) bool {
	decoder := jsontext.NewDecoder(bytes.NewReader(content))
	for {
		token, err := decoder.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil || token.Kind() == 'n' {
			return false
		}
	}
	return json.Unmarshal(content, target, json.RejectUnknownMembers(true)) == nil
}

func configInvalid(message string) *Error { return failure("config_invalid", message, 400) }

func ParseConfig(content []byte) (Config, error) {
	cfg := DefaultConfig()
	if !decodeStrict(content, &cfg) {
		return Config{}, configInvalid("备份配置 JSON 无效")
	}
	return NormalizeAndValidate(cfg)
}

func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// 损坏的软链接不是配置缺失，不能据此重新初始化。
		if _, linkErr := os.Lstat(path); errors.Is(linkErr, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
	}
	if err != nil {
		return Config{}, configInvalid("无法读取备份配置")
	}
	return ParseConfig(b)
}

func NormalizeAndValidate(cfg Config) (Config, error) {
	w := &cfg.WebDAV
	if w.ProxyMode != "auto" && w.ProxyMode != "always" && w.ProxyMode != "never" {
		return Config{}, configInvalid("代理模式必须为 auto、always 或 never")
	}
	if w.MaxSnapshots < 0 || w.MaxSnapshots > MaxWebDAVSnapshots {
		return Config{}, configInvalid("快照保留数必须为 0 至 10")
	}
	w.URL = strings.TrimSpace(w.URL)
	if w.URL != "" {
		u, err := url.Parse(w.URL)
		if err != nil || !utf8.ValidString(w.URL) || (u.Scheme != "https" && u.Scheme != "http") ||
			u.Hostname() == "" || u.User != nil || strings.ContainsAny(w.URL, "?#\\") || strings.ContainsFunc(u.Path, unicode.IsControl) {
			return Config{}, configInvalid("WebDAV 地址必须是无凭据、查询或片段的 HTTP(S) 地址")
		}
		w.URL = strings.TrimRight(u.String(), "/")
		if u.Path != "" && strings.Trim(u.Path, "/") == "" {
			w.URL += "/"
		}
	}
	if !utf8.ValidString(w.Directory) || strings.ContainsFunc(w.Directory, unicode.IsControl) || strings.Contains(w.Directory, "\\") {
		return Config{}, configInvalid("WebDAV 目录无效")
	}
	var segments []string
	for part := range strings.SplitSeq(w.Directory, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return Config{}, configInvalid("WebDAV 目录不能包含上级路径")
		default:
			segments = append(segments, part)
		}
	}
	w.Directory = strings.Join(segments, "/")
	if strings.ContainsAny(w.Username, "\r\n\x00") || strings.ContainsAny(w.Password, "\r\n\x00") || !utf8.ValidString(w.Username) || !utf8.ValidString(w.Password) {
		return Config{}, configInvalid("WebDAV 凭据包含无效字符")
	}
	return cfg, nil
}

func ParseConfigPatch(content []byte) (ConfigPatch, error) {
	var p ConfigPatch
	if !decodeStrict(content, &p) {
		return ConfigPatch{}, failure("invalid", "备份配置补丁无效", 400)
	}
	return p, nil
}

func ApplyPatch(base Config, patch ConfigPatch) (Config, error) {
	p := patch.WebDAV
	if p != nil {
		w := &base.WebDAV
		if p.URL != nil {
			w.URL = *p.URL
		}
		if p.Directory != nil {
			w.Directory = *p.Directory
		}
		if p.Username != nil {
			w.Username = *p.Username
		}
		if p.ProxyMode != nil {
			w.ProxyMode = *p.ProxyMode
		}
		if p.MaxSnapshots != nil {
			w.MaxSnapshots = *p.MaxSnapshots
		}
		if p.Password != nil && *p.Password != "" {
			if p.ClearPassword {
				return Config{}, failure("invalid", "不能同时设置和清除密码", 400)
			}
			w.Password = *p.Password
		} else if p.ClearPassword {
			w.Password = ""
		}
	}
	return NormalizeAndValidate(base)
}

func SaveConfigAtomic(path string, cfg Config) error {
	cfg, err := NormalizeAndValidate(cfg)
	if err != nil {
		return err
	}
	b, err := json.Marshal(cfg, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return configInvalid("备份配置无法编码")
	}
	if err = provider.WriteAtomic(path, append(b, '\n'), 0o600); err != nil {
		return failure("config_invalid", "无法保存备份配置", 500)
	}
	return nil
}
