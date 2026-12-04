package backup

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/paths"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/provider"
)

const (
	SectionSingBoxConfig = "singbox_config"
	SectionRules         = "rules"
	SectionInbound       = "inbound"
	SectionModule        = "module"
	SectionCatalog       = "catalog"
	maxEntries           = 2048
	maxFileBytes         = 32 << 20
	maxTotalBytes        = 128 << 20
	manifestName         = "manifest.json"
	mainName             = "config/singbox/config.json"
	rulesPrefix          = "config/singbox/rules/"
	inboundName          = "config/inbound/inbound.json"
	moduleName           = "config/module.json"
	catalogPrefix        = "data/catalog/"
	snapshotLayout       = "20060102-150405"
)

var snapshotPattern = regexp.MustCompile(`^netproxy-backup-[0-9]{8}-[0-9]{6}\.zip$`)
var groupPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func validGroup(id string) bool {
	return id != "staging" && !strings.Contains(id, "..") && groupPattern.MatchString(id)
}

func SnapshotFilename(now time.Time) string {
	return "netproxy-backup-" + now.UTC().Format(snapshotLayout) + ".zip"
}

func IsSnapshotFilename(name string) bool { return snapshotPattern.MatchString(name) }
func AllSections() []string {
	return []string{SectionSingBoxConfig, SectionRules, SectionInbound, SectionModule, SectionCatalog}
}

func NormalizeSections(input []string) ([]string, error) {
	order := AllSections()
	if input == nil {
		return order, nil
	}
	if len(input) == 0 {
		return nil, failure("invalid", "至少选择一个分项", 400)
	}
	for _, s := range input {
		if !slices.Contains(order, s) {
			return nil, failure("invalid", "未知备份分项", 400)
		}
	}
	return slices.DeleteFunc(order, func(s string) bool { return !slices.Contains(input, s) }), nil
}

type Summary struct {
	RuleFiles       int `json:"rule_files"`
	LocalRuleFiles  int `json:"local_rule_files"`
	RemoteRuleFiles int `json:"remote_rule_files"`
	CatalogGroups   int `json:"catalog_groups"`
	CatalogNodes    int `json:"catalog_nodes"`
}

type Manifest struct {
	Schema        int      `json:"schema"`
	CreatedAt     string   `json:"created_at"`
	ModuleVersion string   `json:"module_version,omitempty"`
	Sections      []string `json:"sections"`
	Summary       Summary  `json:"summary"`
}

type Preview struct {
	Manifest Manifest `json:"manifest"`
	Files    int      `json:"files"`
	Size     int64    `json:"size"`
}

type Sources struct {
	ModuleConfig  string
	InboundConfig string
	SingBoxDir    string
	CatalogRoot   string
	ModuleProp    string
}

func archiveInvalid() *Error {
	return failure("archive_invalid", "备份归档或分项文件无效", 422)
}

func tooLarge() *Error {
	return failure("archive_too_large", "备份条目数或大小超过限制", 413)
}

func fileSection(name string) string {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	switch name {
	case mainName:
		return SectionSingBoxConfig
	case inboundName:
		return SectionInbound
	case moduleName:
		return SectionModule
	}
	if rel, ok := strings.CutPrefix(name, rulesPrefix); ok && rel != "" {
		for segment := range strings.SplitSeq(rel, "/") {
			if strings.HasSuffix(segment, ".lock") {
				return ""
			}
		}
		return SectionRules
	}
	if rel, ok := strings.CutPrefix(name, catalogPrefix); ok {
		id, file, _ := strings.Cut(rel, "/")
		if validGroup(id) && (file == "provider.json" || file == "meta.json") {
			return SectionCatalog
		}
	}
	return ""
}

type sourceFile struct {
	name, disk string
	info       os.FileInfo
}

type collection struct {
	files   []sourceFile
	summary Summary
	total   int64
}

func (c *collection) add(name, disk string) error {
	if fileSection(name) == "" {
		return archiveInvalid()
	}
	info, err := os.Lstat(disk)
	if err != nil || !info.Mode().IsRegular() {
		return archiveInvalid()
	}
	if len(c.files) >= maxEntries-1 || info.Size() > maxFileBytes || info.Size() > maxTotalBytes-c.total {
		return tooLarge()
	}
	c.total += info.Size()
	c.files = append(c.files, sourceFile{name, disk, info})
	return nil
}

func plainDir(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir()
}

// sourceDir 不跟随模块布局中间层（如 config 或 data）的软链接；更上层是调用方提供的模块挂载位置。
func sourceDir(dir string) bool {
	parent := filepath.Dir(dir)
	return plainDir(dir) && ((filepath.Base(parent) != "config" && filepath.Base(parent) != "data") || plainDir(parent))
}

func (c *collection) collect(ctx context.Context, s Sources, section string) error {
	start := len(c.files)
	switch section {
	case SectionSingBoxConfig:
		if !sourceDir(s.SingBoxDir) {
			return archiveInvalid()
		}
		return c.add(mainName, paths.SingBoxConfig(s.SingBoxDir))
	case SectionInbound:
		if !sourceDir(filepath.Dir(s.InboundConfig)) {
			return archiveInvalid()
		}
		return c.add(inboundName, s.InboundConfig)
	case SectionModule:
		if !sourceDir(filepath.Dir(s.ModuleConfig)) {
			return archiveInvalid()
		}
		return c.add(moduleName, s.ModuleConfig)
	case SectionRules:
		if !sourceDir(s.SingBoxDir) {
			return archiveInvalid()
		}
		dir := paths.SingBoxRulesDir(s.SingBoxDir)
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, e error) error {
			if e != nil {
				return archiveInvalid()
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if strings.HasSuffix(d.Name(), ".lock") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return archiveInvalid()
			}
			rel = filepath.ToSlash(rel)
			if err = c.add(rulesPrefix+rel, p); err != nil {
				return err
			}
			c.summary.RuleFiles++
			if strings.HasPrefix(rel, "local/") {
				c.summary.LocalRuleFiles++
			}
			if strings.HasPrefix(rel, "remote/") {
				c.summary.RemoteRuleFiles++
			}
			return nil
		})
		if err != nil {
			return err
		}
	case SectionCatalog:
		if !sourceDir(s.CatalogRoot) {
			return archiveInvalid()
		}
		entries, err := os.ReadDir(s.CatalogRoot)
		if err != nil {
			return archiveInvalid()
		}
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return err
			}
			id := entry.Name()
			if !validGroup(id) || (!entry.IsDir() && strings.HasSuffix(id, ".lock")) {
				continue
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return archiveInvalid()
			}
			if !entry.IsDir() {
				continue
			}
			for _, name := range []string{"meta.json", "provider.json"} {
				disk := filepath.Join(s.CatalogRoot, id, name)
				if err = c.add(catalogPrefix+id+"/"+name, disk); err != nil {
					return err
				}
				if name == "provider.json" {
					doc, err := provider.LoadAllowEmpty(ctx, disk)
					if err != nil {
						return archiveInvalid()
					}
					c.summary.CatalogNodes += len(provider.Inspect(doc))
				}
			}
			c.summary.CatalogGroups++
		}
	}
	if len(c.files) == start {
		return archiveInvalid()
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func moduleVersionFrom(file string) (string, error) {
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", archiveInvalid()
	}
	if info.Size() > maxFileBytes {
		return "", tooLarge()
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, maxFileBytes))
	for scanner.Scan() {
		if v, ok := strings.CutPrefix(scanner.Text(), "version="); ok {
			return strings.TrimSpace(v), nil
		}
	}
	return "", scanner.Err()
}

func zipEntry(w *zip.Writer, name string, now time.Time) (io.Writer, error) {
	h := zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now.UTC()}
	h.SetMode(0o600)
	return w.CreateHeader(&h)
}

func (f sourceFile) write(ctx context.Context, z *zip.Writer, now time.Time) error {
	in, err := os.Open(f.disk)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !os.SameFile(f.info, info) || f.info.Size() != info.Size() {
		return archiveInvalid()
	}
	dst, err := zipEntry(z, f.name, now)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, io.LimitReader(contextReader{ctx, in}, info.Size()+1))
	if err != nil {
		return err
	}
	if n != info.Size() {
		return archiveInvalid()
	}
	return nil
}

// Pack 只在调用方持有快照锁期间读取源文件，不自行加锁。
func Pack(ctx context.Context, s Sources, sections []string, moduleVersion string, now time.Time, output io.Writer) (Manifest, error) {
	sections, err := NormalizeSections(sections)
	if err != nil {
		return Manifest{}, err
	}
	var c collection
	for _, section := range sections {
		if err = ctx.Err(); err != nil {
			return Manifest{}, err
		}
		if err = c.collect(ctx, s, section); err != nil {
			return Manifest{}, err
		}
	}
	if moduleVersion == "" && s.ModuleProp != "" {
		moduleVersion, err = moduleVersionFrom(s.ModuleProp)
		if err != nil {
			return Manifest{}, err
		}
	}
	m := Manifest{1, now.UTC().Format(time.RFC3339), moduleVersion, sections, c.summary}
	b, err := json.Marshal(m, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return Manifest{}, archiveInvalid()
	}
	if len(b) > maxFileBytes || int64(len(b))+c.total > maxTotalBytes {
		return Manifest{}, tooLarge()
	}
	z := zip.NewWriter(output)
	dst, err := zipEntry(z, manifestName, now)
	if err != nil {
		return Manifest{}, err
	}
	if _, err = dst.Write(b); err != nil {
		return Manifest{}, err
	}
	slices.SortFunc(c.files, func(a, b sourceFile) int { return strings.Compare(a.name, b.name) })
	for _, f := range c.files {
		if err = f.write(ctx, z, now); err != nil {
			return Manifest{}, err
		}
	}
	if err = ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err = z.Close(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

type checkedArchive struct {
	preview Preview
	files   []*zip.File
}

func readArchive(r io.ReaderAt, size int64) (checkedArchive, error) {
	var a checkedArchive
	z, err := zip.NewReader(r, size)
	if err != nil {
		return a, archiveInvalid()
	}
	if len(z.File) > maxEntries {
		return a, tooLarge()
	}
	seen := map[string]bool{}
	counts := map[string]int{}
	var total uint64
	var manifest *zip.File
	for _, f := range z.File {
		name := f.Name
		if seen[name] || !f.Mode().IsRegular() {
			return a, archiveInvalid()
		}
		seen[name] = true
		if f.UncompressedSize64 > maxFileBytes || f.UncompressedSize64 > maxTotalBytes-total {
			return a, tooLarge()
		}
		total += f.UncompressedSize64
		if name == manifestName {
			manifest = f
			continue
		}
		section := fileSection(name)
		if section == "" {
			return a, archiveInvalid()
		}
		counts[section]++
		a.files = append(a.files, f)
	}
	if manifest == nil {
		return a, archiveInvalid()
	}
	in, err := manifest.Open()
	if err != nil {
		return a, archiveInvalid()
	}
	b, err := io.ReadAll(io.LimitReader(in, maxFileBytes+1))
	in.Close()
	if err != nil || uint64(len(b)) != manifest.UncompressedSize64 {
		return a, archiveInvalid()
	}
	m := &a.preview.Manifest
	if !decodeStrict(b, m) || m.Schema != 1 || m.CreatedAt == "" || len(m.Sections) == 0 {
		return a, archiveInvalid()
	}
	sections, err := NormalizeSections(m.Sections)
	if err != nil || len(sections) != len(m.Sections) || len(counts) != len(sections) {
		return a, archiveInvalid()
	}
	for _, s := range sections {
		if counts[s] == 0 {
			return a, archiveInvalid()
		}
	}
	for name := range seen {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if seen[dir] {
				return a, archiveInvalid()
			}
		}
		if fileSection(name) == SectionCatalog {
			prefix := path.Dir(name) + "/"
			if !seen[prefix+"provider.json"] || !seen[prefix+"meta.json"] {
				return a, archiveInvalid()
			}
		}
	}
	a.preview.Files = len(a.files)
	a.preview.Size = size
	return a, nil
}

func (a checkedArchive) copyFiles(root *os.Root, selected []string) error {
	var total int64
	for _, f := range a.files {
		limit := min(int64(maxFileBytes), maxTotalBytes-total)
		var dst io.Writer = io.Discard
		var file *os.File
		if root != nil && slices.Contains(selected, fileSection(f.Name)) {
			var err error
			file, err = openExtracted(root, f.Name)
			if err != nil {
				return err
			}
			dst = file
		}
		n, err := copyEntry(f, dst, limit)
		if file != nil {
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				_ = root.Remove(filepath.FromSlash(f.Name))
			}
		}
		if err != nil {
			return err
		}
		total += n
	}
	return nil
}

func copyEntry(f *zip.File, dst io.Writer, limit int64) (int64, error) {
	r, err := f.Open()
	if err != nil {
		return 0, archiveInvalid()
	}
	defer r.Close()
	n, err := io.Copy(dst, io.LimitReader(r, limit+1))
	if n > limit {
		return 0, tooLarge()
	}
	if err != nil || uint64(n) != f.UncompressedSize64 {
		return 0, archiveInvalid()
	}
	return n, nil
}

func openExtracted(root *os.Root, name string) (*os.File, error) {
	dir := "."
	for part := range strings.SplitSeq(path.Dir(name), "/") {
		dir = filepath.Join(dir, part)
		err := root.Mkdir(dir, 0o700)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, archiveInvalid()
		}
	}
	return root.OpenFile(filepath.FromSlash(name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
}

func Inspect(r io.ReaderAt, size int64) (Preview, error) {
	a, err := readArchive(r, size)
	if err != nil {
		return Preview{}, err
	}
	if err = a.copyFiles(nil, nil); err != nil {
		return Preview{}, err
	}
	return a.preview, nil
}

// Extract 的目标是调用方私有的暂存目录，不替换已有文件；调用方仅在整批成功后使用结果。
func Extract(r io.ReaderAt, size int64, destDir string, selectedSections []string) (Preview, error) {
	a, err := readArchive(r, size)
	if err != nil {
		return Preview{}, err
	}
	if selectedSections == nil {
		selectedSections = a.preview.Manifest.Sections
	}
	selected, err := NormalizeSections(selectedSections)
	if err != nil {
		return Preview{}, err
	}
	for _, s := range selected {
		if !slices.Contains(a.preview.Manifest.Sections, s) {
			return Preview{}, failure("section_missing", "备份中缺少请求的分项", 422)
		}
	}
	if err = os.MkdirAll(destDir, 0o700); err != nil {
		return Preview{}, err
	}
	if !plainDir(destDir) {
		return Preview{}, archiveInvalid()
	}
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return Preview{}, err
	}
	defer root.Close()
	if err = a.copyFiles(root, selected); err != nil {
		return Preview{}, err
	}
	return a.preview, nil
}
