package backup

import (
	json "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	v, ok := errors.AsType[*Error](err)
	if !ok || v.Code != code {
		t.Fatalf("错误 = %v，期望 %s", err, code)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings", "backup.json")
	base, err := LoadConfig(path)
	if err != nil || base != DefaultConfig() {
		t.Fatal(base, err)
	}
	cfg, err := ParseConfig([]byte(`{"webdav":{"url":" HTTP://example.test/base/// ","directory":"/a//b/","password":"fixture-only"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err = SaveConfigAtomic(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil || got != cfg {
		t.Fatal(got, err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	pub := got.Public()
	if !pub.WebDAV.HasPassword || !pub.WebDAV.PlaintextHTTP || !pub.WebDAV.Configured || pub.WebDAV.Directory != "a/b" || pub.WebDAV.URL != "http://example.test/base" {
		t.Fatal(pub)
	}
	b, err := json.Marshal(pub, json.Deterministic(true))
	if err != nil || strings.Contains(string(b), "fixture-only") || strings.Contains(string(b), `"password"`) {
		t.Fatal(string(b), err)
	}
	if err = os.WriteFile(path, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = LoadConfig(path)
	wantCode(t, err, "backup.config_invalid")
}

func TestConfigMaxSnapshotsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"webdav":{"max_snapshots":0}}`, 0},
		{`{"webdav":{"max_snapshots":10}}`, 10},
	} {
		cfg, err := ParseConfig([]byte(tc.body))
		if err != nil || cfg.WebDAV.MaxSnapshots != tc.want {
			t.Fatalf("max_snapshots = %d，错误 = %v，期望 %d 且无错误", cfg.WebDAV.MaxSnapshots, err, tc.want)
		}
	}
}

func TestRejectInvalidConfig(t *testing.T) {
	for _, body := range []string{
		`null`,
		`{"webdav":null}`,
		`{"webdav":{"unknown":""}}`,
		`{"webdav":{"url":null}}`,
		`{"webdav":{},"webdav":{}}`,
		`{"webdav":{"url":"https://u:p@host"}}`,
		`{"webdav":{"url":"https://host?"}}`,
		`{"webdav":{"url":"https://host#"}}`,
		`{"webdav":{"url":"file://host/file"}}`,
		`{"webdav":{"proxy_mode":""}}`,
		`{"webdav":{"directory":"a/../b"}}`,
		`{"webdav":{"username":"a\rb"}}`,
		`{"webdav":{"password":"a\u0000b"}}`,
		`{"webdav":{"max_snapshots":11}}`,
		`{"webdav":{"max_snapshots":-1}}`,
	} {
		_, err := ParseConfig([]byte(body))
		wantCode(t, err, "backup.config_invalid")
	}
}

func TestPasswordPatch(t *testing.T) {
	base := DefaultConfig()
	base.WebDAV.Password = "old"
	for _, tc := range []struct{ body, want string }{
		{`{"webdav":{"username":"x"}}`, "old"},
		{`{"webdav":{"password":""}}`, "old"},
		{`{"webdav":{"password":"new"}}`, "new"},
		{`{"webdav":{"clear_password":true}}`, ""},
	} {
		patch, err := ParseConfigPatch([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ApplyPatch(base, patch)
		if err != nil || got.WebDAV.Password != tc.want {
			t.Fatal(tc.body, err)
		}
	}
	p, _ := ParseConfigPatch([]byte(`{"webdav":{"password":"new","clear_password":true}}`))
	_, err := ApplyPatch(base, p)
	wantCode(t, err, "backup.invalid")
	_, err = ParseConfigPatch([]byte(`{"webdav":{"password":null}}`))
	wantCode(t, err, "backup.invalid")
}
