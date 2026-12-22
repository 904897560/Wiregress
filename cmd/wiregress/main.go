// Wiregress：Windows 托盘程序，用户态 WireGuard + SOCKS5/HTTP 代理。
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"wiregress/internal/config"
	"wiregress/internal/logx"
	"wiregress/internal/platform"
	"wiregress/internal/service"
	"wiregress/internal/ui"
	"wiregress/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Wiregress:", err)
		os.Exit(1)
	}
}

// logSidecar 记录使用的同目录配置文件和被跳过的文件（不记录内容）。
func logSidecar(logger *log.Logger, res config.SidecarResult, err error) {
	for _, sk := range res.Skipped {
		logger.Printf("sidecar config %s is invalid, skipped: %s", filepath.Base(sk.Path), sk.Reason)
	}
	switch {
	case err != nil:
		logger.Printf("sidecar config error: %v", err)
	case res.Found && res.Imported:
		logger.Printf("using sidecar config %s (changed, imported)", filepath.Base(res.Path))
	case res.Found:
		logger.Printf("using sidecar config %s (unchanged, keeping local config)", filepath.Base(res.Path))
	}
}

func run() error {
	dir, err := platform.DataDir()
	if err != nil {
		return err
	}
	release, first, err := platform.SingleInstance("Wiregress-single-instance")
	if err != nil {
		return err
	}
	if !first {
		return nil // 已有实例在运行
	}
	defer release()

	logw, err := logx.New(logx.Options{Path: filepath.Join(dir, "wiregress.log")})
	if err != nil {
		return err
	}
	defer logw.Close()
	logger := logw.Logger()

	cfgPath := filepath.Join(dir, "config.json")
	// 从旧版 wgproxy 迁移配置（新目录没有 config.json 而旧目录有时复制，不删除旧目录）。
	if res, err := platform.MigrateLegacy(dir); err != nil {
		logger.Printf("failed to migrate legacy config: %v", err)
	} else if res.ConfigCopied {
		logger.Printf("migrated legacy wgproxy config: %s -> %s", res.From, res.To)
	}
	if err := platform.MigrateAutostart(); err != nil {
		logger.Printf("failed to migrate autostart entry: %v", err)
	}
	set, err := config.Load(cfgPath)
	if err != nil {
		logger.Printf("failed to load config: %v", err)
		return err
	}

	// exe 同目录的 wiregress.conf（或其他有效的 *.conf）：内容变化时导入，并每次启动自动连接。
	var sidecar config.SidecarResult
	var sidecarErr error
	if exeDir, err := config.ExeDir(); err != nil {
		logger.Printf("cannot determine executable directory, skipping sidecar config: %v", err)
	} else {
		sidecar, sidecarErr = config.ImportSidecar(exeDir, set)
		logSidecar(logger, sidecar, sidecarErr)
		if sidecar.Imported {
			if err := set.Validate(); err != nil {
				logger.Printf("imported sidecar config failed validation: %v", err)
			}
			if err := set.Save(cfgPath); err != nil {
				logger.Printf("failed to save sidecar config: %v", err)
			}
		}
	}

	svc := service.New(logger)
	exeDir, _ := config.ExeDir() // 失败时为空：FTP 不隐藏 .conf，且必须显式设置根目录
	svc.ExeDir = exeDir
	app := ui.NewApp(svc, logw, logger, cfgPath, set)
	app.ExeDir = exeDir
	if sidecar.Found {
		app.SetSidecar(filepath.Base(sidecar.Path), "")
	} else if sidecarErr != nil {
		app.SetSidecar("", sidecarErr.Error())
	}
	svc.Limiter = app.Limiter // 远程管理和 Telnet Shell 共用同一个登录限速器
	svc.AdminHandler = ui.NewRemoteWeb(app).Handler()
	web, err := ui.NewWeb(app)
	if err != nil {
		return err
	}
	if err := web.Start(); err != nil {
		return err
	}
	defer web.Close()
	logger.Printf("Wiregress %s started, web UI listening on 127.0.0.1:%d", version.String(), web.Port())

	if sidecar.Found {
		// 有有效的同目录配置：每次启动都自动连接，忽略 AutoConnect，不打开浏览器。
		go func() {
			if err := app.Connect(); err != nil {
				logger.Printf("auto-connect failed: %v", err)
			}
		}()
	} else if set.WGConfig == "" {
		// 首次运行：直接打开配置页，让用户导入配置
		_ = web.Open(platform.OpenBrowser)
	} else if set.AutoConnect {
		go func() {
			if err := app.Connect(); err != nil {
				logger.Printf("auto-connect failed: %v", err)
			}
		}()
	}

	err = ui.RunTray(app, web)
	svc.Stop()
	return err
}
