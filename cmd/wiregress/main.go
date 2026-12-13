// Wiregress：Windows 托盘程序，用户态 WireGuard + SOCKS5/HTTP 代理。
package main

import (
	"fmt"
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
		logger.Printf("迁移旧版配置失败: %v", err)
	} else if res.ConfigCopied {
		logger.Printf("已从旧版 wgproxy 目录迁移配置: %s -> %s", res.From, res.To)
	}
	if err := platform.MigrateAutostart(); err != nil {
		logger.Printf("迁移开机自启项失败: %v", err)
	}
	set, err := config.Load(cfgPath)
	if err != nil {
		logger.Printf("读取配置失败: %v", err)
		return err
	}

	svc := service.New(logger)
	app := ui.NewApp(svc, logw, logger, cfgPath, set)
	web, err := ui.NewWeb(app)
	if err != nil {
		return err
	}
	if err := web.Start(); err != nil {
		return err
	}
	defer web.Close()
	logger.Printf("Wiregress %s 启动，配置页监听 127.0.0.1:%d", version.String(), web.Port())

	if set.WGConfig == "" {
		// 首次运行：直接打开配置页，让用户导入配置
		_ = web.Open(platform.OpenBrowser)
	} else if set.AutoConnect {
		go func() {
			if err := app.Connect(); err != nil {
				logger.Printf("自动连接失败: %v", err)
			}
		}()
	}

	err = ui.RunTray(app, web)
	svc.Stop()
	return err
}
