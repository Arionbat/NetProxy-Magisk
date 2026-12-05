package main

import (
	"context"
	"flag"
	"os"
	"strings"

	bk "github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/backup"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/contract"
	"github.com/Fanju6/NetProxy-Magisk/src/native/netproxy/internal/module"
)

func (c *cli) backupConfig(ctx context.Context, args []string) (string, bk.PublicConfig, error) {
	f := newFlagSet("backup config")
	url := f.String("url", "", "")
	dir := f.String("dir", "", "")
	user := f.String("user", "", "")
	password := f.String("password", "", "")
	file := f.String("password-file", "", "")
	clear := f.Bool("clear-password", false, "")
	proxy := f.String("proxy-mode", "", "")
	max := f.Int("max-snapshots", 0, "")
	var zero bk.PublicConfig
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return "", zero, usageError("备份配置参数无效")
	}
	if f.NFlag() == 0 {
		data, err := module.ReadBackupConfig(ctx, c.options)
		return "backup.config", data, err
	}
	p := bk.WebDAVPatch{ClearPassword: *clear}
	seen := map[string]bool{}
	f.Visit(func(v *flag.Flag) {
		seen[v.Name] = true
		switch v.Name {
		case "url":
			p.URL = url
		case "dir":
			p.Directory = dir
		case "user":
			p.Username = user
		case "password":
			p.Password = password
		case "proxy-mode":
			p.ProxyMode = proxy
		case "max-snapshots":
			p.MaxSnapshots = max
		}
	})
	if seen["password-file"] && seen["password"] || *clear && (seen["password-file"] || seen["password"]) {
		return "", zero, usageError("密码设置方式不能同时使用")
	}
	if seen["password-file"] {
		content, err := os.ReadFile(*file)
		if err != nil {
			return "", zero, usageError("无法读取密码文件")
		}
		v := string(content)
		if rest, ok := strings.CutSuffix(v, "\r\n"); ok {
			v = rest
		} else {
			v = strings.TrimSuffix(v, "\n")
		}
		p.Password = &v
	}
	data, err := module.SaveBackupConfig(ctx, c.options, bk.ConfigPatch{WebDAV: &p})
	return "backup.config_saved", data, err
}

func (c *cli) backup(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError("缺少备份命令")
	}
	action := args[0]
	args = args[1:]
	var data any
	var code, message string
	var err error
	if action == "config" {
		code, data, err = c.backupConfig(ctx, args)
		message = "备份设置"
		if code == "backup.config_saved" {
			message = "备份设置已保存"
		}
	} else {
		var target string
		var needsTarget bool
		f := newFlagSet("backup")
		var sections []string
		var remote bool
		switch action {
		case "preview", "export", "import", "pull", "delete":
			needsTarget = true
			if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
				if args[0] == "" {
					return usageError("缺少备份目标")
				}
				target, args = args[0], args[1:]
			}
		case "test", "list", "push":
		default:
			return usageError("未知备份命令")
		}
		switch action {
		case "preview":
			f.BoolVar(&remote, "remote", false, "")
		case "export", "import", "pull", "push":
			f.Func("sections", "", func(v string) error { var e error; sections, e = bk.NormalizeSections(strings.Split(v, ",")); return e })
		}
		if e := f.Parse(args); e != nil {
			return usageError("备份命令参数无效")
		}
		if needsTarget && target == "" {
			if f.NArg() != 1 || f.Arg(0) == "" {
				return usageError("需要一个备份目标")
			}
			target = f.Arg(0)
		} else if f.NArg() != 0 {
			return usageError("备份命令参数无效")
		}
		switch action {
		case "test":
			data, err = module.TestBackupWebDAV(ctx, c.options, nil)
			code, message = "backup.tested", "WebDAV 连接成功"
		case "export":
			data, err = module.ExportBackupFile(ctx, c.options, sections, target)
			code, message = "backup.exported", "备份已导出"
		case "preview":
			if remote {
				data, err = module.PreviewBackupRemote(ctx, c.options, target)
			} else {
				data, err = module.PreviewBackupLocal(ctx, c.options, target)
			}
			code, message = "backup.previewed", "备份预览"
		case "import":
			data, err = module.RestoreBackupFile(ctx, c.options, target, sections)
			code, message = "backup.imported", "备份已恢复"
		case "list":
			var rows []bk.RemoteSnapshot
			rows, err = module.ListBackupWebDAV(ctx, c.options)
			data = map[string]any{"snapshots": rows}
			code, message = "backup.list", "远端快照"
		case "push":
			data, err = module.PushBackupWebDAV(ctx, c.options, sections)
			code, message = "backup.pushed", "备份已上传"
		case "pull":
			data, err = module.RestoreBackupRemote(ctx, c.options, target, sections)
			code, message = "backup.pulled", "远端备份已恢复"
		case "delete":
			err = module.DeleteBackupWebDAV(ctx, c.options, target)
			data = map[string]string{"name": target}
			code, message = "backup.deleted", "快照已删除"
		}
	}
	if err != nil {
		return err
	}
	writeJSON(os.Stdout, contract.Success(code, message, data))
	return nil
}
