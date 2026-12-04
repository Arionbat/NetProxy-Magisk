package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
)

func put(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixtures(t *testing.T) Sources {
	t.Helper()
	l := paths.New(t.TempDir())
	s := Sources{l.ModuleConfig(), l.InboundConfig(), l.SingBoxDir(), l.Catalog(), l.ModuleProp()}
	for path, content := range map[string]string{
		s.ModuleConfig:                    "module",
		s.InboundConfig:                   "inbound",
		paths.SingBoxConfig(s.SingBoxDir): "main",
		filepath.Join(paths.SingBoxLocalRulesDir(s.SingBoxDir), "a", "rule.json"): "rule A",
		filepath.Join(paths.SingBoxRemoteRulesDir(s.SingBoxDir), "b.srs"):         "rule B",
		filepath.Join(paths.SingBoxRemoteRulesDir(s.SingBoxDir), "b.lock"):        "excluded",
		filepath.Join(s.CatalogRoot, "default", "meta.json"):                      `{}`,
		filepath.Join(s.CatalogRoot, "default", "provider.json"):                  `{"outbounds":[{"type":"socks","tag":"test","server":"127.0.0.1","server_port":1080}]}`,
		filepath.Join(s.CatalogRoot, "empty", "meta.json"):                        `{}`,
		filepath.Join(s.CatalogRoot, "empty", "provider.json"):                    `{"outbounds":[]}`,
		filepath.Join(s.CatalogRoot, "default", "history.jsonl"):                  "excluded",
		filepath.Join(s.CatalogRoot, "staging", "anything"):                       "excluded",
		l.APIConfig():    "excluded",
		l.BackupConfig(): "excluded",
		s.ModuleProp:     "version=1.0\n",
	} {
		put(t, path, content)
	}
	return s
}

func TestSectionsAndSnapshotNames(t *testing.T) {
	got, err := NormalizeSections(nil)
	if err != nil || !slices.Equal(got, AllSections()) {
		t.Fatal(got, err)
	}
	got, err = NormalizeSections([]string{SectionModule, SectionRules, SectionRules})
	if err != nil || !slices.Equal(got, []string{SectionRules, SectionModule}) {
		t.Fatal(got, err)
	}
	for _, s := range [][]string{{}, {"other"}} {
		_, err = NormalizeSections(s)
		wantCode(t, err, "backup.invalid")
	}
	when, _ := time.Parse(time.RFC3339, "2023-01-02T03:04:05+08:00")
	name := SnapshotFilename(when)
	if name != "netproxy-backup-20230101-190405.zip" || !IsSnapshotFilename(name) || IsSnapshotFilename("/"+name) || IsSnapshotFilename(name+".bak") {
		t.Fatal(name)
	}
}

func TestPackInspectExtract(t *testing.T) {
	s := fixtures(t)
	now := time.Unix(1700000000, 0)
	var a, b bytes.Buffer
	m, err := Pack(t.Context(), s, nil, "", now, &a)
	if err != nil {
		t.Fatal(err)
	}
	if m.ModuleVersion != "1.0" || m.Summary != (Summary{2, 1, 1, 2, 1}) {
		t.Fatal(m)
	}
	_, err = Pack(t.Context(), s, nil, "", now, &b)
	if err != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal(err)
	}
	r := bytes.NewReader(a.Bytes())
	size := r.Size()
	z, err := zip.NewReader(r, size)
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) != 10 || z.File[0].Name != manifestName {
		t.Fatal(len(z.File))
	}
	var names []string
	for _, f := range z.File[1:] {
		names = append(names, f.Name)
		if fileSection(f.Name) == "" || f.Mode().Perm() != 0o600 {
			t.Fatal(f.Name)
		}
	}
	if !slices.IsSorted(names) {
		t.Fatal(names)
	}
	p, err := Inspect(r, size)
	if err != nil || p.Files != 9 || p.Size != size {
		t.Fatal(p, err)
	}
	dest := filepath.Join(t.TempDir(), "unpacked")
	_, err = Extract(r, size, dest, []string{SectionModule})
	if err != nil {
		t.Fatal(err)
	}
	v, err := os.ReadFile(filepath.Join(dest, moduleName))
	if err != nil || string(v) != "module" {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dest, inboundName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dest, moduleName)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
	dir := t.TempDir()
	external := t.TempDir()
	if err = os.Symlink(external, filepath.Join(dir, "config")); err != nil {
		t.Fatal(err)
	}
	_, err = Extract(r, size, dir, []string{SectionModule})
	wantCode(t, err, "backup.archive_invalid")
	if _, err = os.Stat(filepath.Join(external, "module.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestPackWithoutModuleProp(t *testing.T) {
	s := fixtures(t)
	if err := os.Remove(s.ModuleProp); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	m, err := Pack(t.Context(), s, []string{SectionModule}, "", time.Now(), &b)
	if err != nil || m.ModuleVersion != "" {
		t.Fatalf("归档版本 = %q, %v", m.ModuleVersion, err)
	}
	r := bytes.NewReader(b.Bytes())
	preview, err := Inspect(r, r.Size())
	if err != nil || preview.Manifest.ModuleVersion != "" || preview.Files != 1 {
		t.Fatalf("预览 = %+v, %v", preview, err)
	}
	dest := t.TempDir()
	if _, err = Extract(r, r.Size(), dest, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, moduleName))
	if err != nil || string(got) != "module" {
		t.Fatalf("解压内容 = %q, %v", got, err)
	}
}

func TestModulePropRejectsUnsafeMetadata(t *testing.T) {
	dir := t.TempDir()
	_, err := moduleVersionFrom(dir)
	wantCode(t, err, "backup.archive_invalid")
	link := filepath.Join(dir, "link")
	if err = os.Symlink(filepath.Join(dir, "absent"), link); err != nil {
		t.Fatal(err)
	}
	_, err = moduleVersionFrom(link)
	wantCode(t, err, "backup.archive_invalid")
	large := filepath.Join(dir, "large")
	put(t, large, "")
	if err = os.Truncate(large, maxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	_, err = moduleVersionFrom(large)
	wantCode(t, err, "backup.archive_too_large")
}

func TestPackRejectsUnsafeSources(t *testing.T) {
	s := fixtures(t)
	bad := filepath.Join(paths.SingBoxRulesDir(s.SingBoxDir), "redirect")
	if err := os.Symlink(s.ModuleProp, bad); err != nil {
		t.Fatal(err)
	}
	_, err := Pack(t.Context(), s, []string{SectionRules}, "", time.Now(), io.Discard)
	wantCode(t, err, "backup.archive_invalid")
	if err = os.Remove(filepath.Join(s.CatalogRoot, "empty", "meta.json")); err != nil {
		t.Fatal(err)
	}
	_, err = Pack(t.Context(), s, []string{SectionCatalog}, "", time.Now(), io.Discard)
	wantCode(t, err, "backup.archive_invalid")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = Pack(ctx, s, nil, "", time.Now(), io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func syntheticZip(t *testing.T, manifest string, names []string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i, name := range append([]string{manifestName}, names...) {
		h := zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(0o600)
		if strings.HasSuffix(name, "link") {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		w, err := z.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		v := "fixture-data"
		if i == 0 {
			v = manifest
		}
		if _, err = io.WriteString(w, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func manifestJSON(t *testing.T, sections ...string) string {
	b, err := json.Marshal(Manifest{Schema: 1, CreatedAt: "2024-01-02T01:23:45Z", Sections: sections}, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRejectInvalidArchive(t *testing.T) {
	rules := manifestJSON(t, SectionRules)
	for _, tc := range []struct {
		m     string
		names []string
	}{
		{rules, []string{"/absolute"}},
		{rules, []string{rulesPrefix + "../escape"}},
		{rules, []string{rulesPrefix + "./r"}},
		{rules, []string{rulesPrefix + "w\\file"}},
		{rules, []string{rulesPrefix + "a\nb"}},
		{rules, []string{rulesPrefix + "link"}},
		{rules, []string{rulesPrefix + "r", rulesPrefix + "r"}},
		{rules, []string{rulesPrefix + "a.lock"}},
		{rules, []string{rulesPrefix + "a", rulesPrefix + "a/b"}},
		{rules, []string{"config/api.json"}},
		{rules, []string{moduleName}},
		{rules, nil},
		{manifestJSON(t, SectionCatalog), []string{catalogPrefix + "default/meta.json"}},
		{manifestJSON(t, SectionCatalog), []string{catalogPrefix + "staging/meta.json", catalogPrefix + "staging/provider.json"}},
		{strings.Replace(rules, `"schema":1`, `"schema":2`, 1), []string{rulesPrefix + "a"}},
		{strings.Replace(rules, `"schema":1`, `"unknown":0,"schema":1`, 1), []string{rulesPrefix + "a"}},
		{strings.Replace(rules, `"rule_files":0`, `"rule_files":null`, 1), []string{rulesPrefix + "a"}},
	} {
		b := syntheticZip(t, tc.m, tc.names)
		_, err := Inspect(bytes.NewReader(b), int64(len(b)))
		wantCode(t, err, "backup.archive_invalid")
	}
	b := syntheticZip(t, rules, []string{rulesPrefix + "good"})
	r := bytes.NewReader(b)
	_, err := Extract(r, r.Size(), t.TempDir(), []string{SectionCatalog})
	wantCode(t, err, "backup.section_missing")
	i := bytes.Index(b, []byte("fixture-data"))
	b[i] ^= 1
	_, err = Inspect(r, r.Size())
	wantCode(t, err, "backup.archive_invalid")
}

func TestArchiveSizeLimits(t *testing.T) {
	m := manifestJSON(t, SectionRules)
	names := make([]string, maxEntries)
	for i := range names {
		names[i] = rulesPrefix + "a"
	}
	b := syntheticZip(t, m, names)
	_, err := Inspect(bytes.NewReader(b), int64(len(b)))
	wantCode(t, err, "backup.archive_too_large")
	b = syntheticZip(t, m, []string{rulesPrefix + "r"})
	i := bytes.LastIndex(b, []byte("PK\x01\x02"))
	binary.LittleEndian.PutUint32(b[i+24:], maxFileBytes+1)
	_, err = Inspect(bytes.NewReader(b), int64(len(b)))
	wantCode(t, err, "backup.archive_too_large")
}

func TestArchiveChecksTotalAndActualSize(t *testing.T) {
	names := []string{rulesPrefix + "a", rulesPrefix + "b", rulesPrefix + "c", rulesPrefix + "d"}
	b := syntheticZip(t, manifestJSON(t, SectionRules), names)
	signature := []byte("PK\x01\x02")
	i := bytes.Index(b, signature)
	for range names {
		next := bytes.Index(b[i+4:], signature)
		if next < 0 {
			t.Fatal("缺少目录项")
		}
		i += 4 + next
		binary.LittleEndian.PutUint32(b[i+24:], maxFileBytes)
	}
	_, err := Inspect(bytes.NewReader(b), int64(len(b)))
	wantCode(t, err, "backup.archive_too_large")
	b = syntheticZip(t, manifestJSON(t, SectionRules), names[:1])
	i = bytes.LastIndex(b, signature)
	binary.LittleEndian.PutUint32(b[i+24:], 1)
	dest := t.TempDir()
	_, err = Extract(bytes.NewReader(b), int64(len(b)), dest, nil)
	wantCode(t, err, "backup.archive_invalid")
	if _, err = os.Stat(filepath.Join(dest, names[0])); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
