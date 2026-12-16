// wiregress-cli：无 GUI 版本，用于 macOS/Linux/Windows 控制台下测试。读取配置文件并启动。
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"wiregress/internal/config"
	"wiregress/internal/logx"
	"wiregress/internal/platform"
	"wiregress/internal/service"
	"wiregress/internal/ui"
	"wiregress/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "wiregress-cli:", err)
		os.Exit(1)
	}
}

// redactedTee 把日志同时写到 logx.Writer（文件和内存缓冲）和脱敏后的 stderr。
type redactedTee struct {
	w   *logx.Writer
	out io.Writer
}

func (t redactedTee) Write(p []byte) (int, error) {
	_, _ = t.out.Write([]byte(t.w.Redact(string(p))))
	return t.w.Write(p)
}

func run() error {
	def, err := config.DefaultPath()
	if err != nil {
		return err
	}
	cfgPath := flag.String("config", def, "config.json 路径")
	importFile := flag.String("import", "", "导入 wg-quick 配置文件并保存到 config.json 后再启动")
	withWeb := flag.Bool("web", false, "同时启动本地配置页并打印其地址")
	showPass := flag.Bool("show-password", false, "在终端打印代理密码")
	logFile := flag.String("log", "", "日志文件路径（默认只输出到 stderr）")
	duration := flag.Duration("duration", 0, "运行指定时长后退出（0 表示一直运行，用于脚本和测试）")
	showVersion := flag.Bool("version", false, "打印版本号后退出")
	flag.Parse()
	if *showVersion {
		fmt.Println("Wiregress", version.String())
		return nil
	}

	if *cfgPath == def {
		// 默认路径下，从旧版 wgproxy 目录迁移配置（不删除旧目录）。
		if res, err := platform.MigrateLegacy(filepath.Dir(def)); err != nil {
			fmt.Fprintln(os.Stderr, "迁移旧版配置失败:", err)
		} else if res.ConfigCopied {
			fmt.Fprintf(os.Stderr, "已从旧版 wgproxy 目录迁移配置: %s -> %s\n", res.From, res.To)
		}
	}

	set, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	// 使用默认配置路径时，处理 exe 同目录的 wiregress.conf（或其他有效的 *.conf）。
	var sidecar config.SidecarResult
	var sidecarErr error
	if *cfgPath == def {
		if exeDir, err := config.ExeDir(); err != nil {
			fmt.Fprintln(os.Stderr, "无法确定 exe 所在目录，跳过同目录配置:", err)
		} else {
			sidecar, sidecarErr = config.ImportSidecar(exeDir, set)
			for _, sk := range sidecar.Skipped {
				fmt.Fprintf(os.Stderr, "同目录配置文件 %s 无效，已跳过: %s\n", filepath.Base(sk.Path), sk.Reason)
			}
			switch {
			case sidecarErr != nil:
				fmt.Fprintln(os.Stderr, "同目录配置错误:", sidecarErr)
			case sidecar.Found && sidecar.Imported:
				fmt.Fprintf(os.Stderr, "使用同目录配置文件 %s（内容有变化，已导入）\n", filepath.Base(sidecar.Path))
			case sidecar.Found:
				fmt.Fprintf(os.Stderr, "使用同目录配置文件 %s（内容未变化，保留本机配置）\n", filepath.Base(sidecar.Path))
			}
			if sidecar.Imported {
				if err := set.Validate(); err != nil {
					return err
				}
				if err := set.Save(*cfgPath); err != nil {
					return err
				}
			}
		}
	}
	if *importFile != "" {
		b, err := os.ReadFile(*importFile)
		if err != nil {
			return err
		}
		set.WGConfig = string(b)
		if err := set.Validate(); err != nil {
			return err
		}
		if err := set.Save(*cfgPath); err != nil {
			return err
		}
	}
	if set.WGConfig == "" {
		return fmt.Errorf("配置里没有 WireGuard 配置，请用 -import 导入，或加 -web 在配置页粘贴（%s）", *cfgPath)
	}

	logw, err := logx.New(logx.Options{Path: *logFile})
	if err != nil {
		return err
	}
	defer logw.Close()
	logw.SetSecrets(set.Secrets()...)
	logger := log.New(redactedTee{w: logw, out: os.Stderr}, "", log.LstdFlags)

	svc := service.New(logger)
	exeDir, _ := config.ExeDir() // 失败时为空：FTP 不隐藏 .conf，且必须显式设置根目录
	svc.ExeDir = exeDir
	app := ui.NewApp(svc, logw, logger, *cfgPath, set)
	app.ExeDir = exeDir
	if sidecar.Found {
		app.SetSidecar(filepath.Base(sidecar.Path), "")
	} else if sidecarErr != nil {
		app.SetSidecar("", sidecarErr.Error())
	}
	svc.Limiter = app.Limiter // 远程管理和 Telnet Shell 共用同一个登录限速器
	svc.AdminHandler = ui.NewRemoteWeb(app).Handler()

	if *withWeb {
		web, err := ui.NewWeb(app)
		if err != nil {
			return err
		}
		if err := web.Start(); err != nil {
			return err
		}
		defer web.Close()
		fmt.Fprintln(os.Stderr, "配置页:", web.URL())
	}

	if err := app.Connect(); err != nil {
		return err
	}
	defer svc.Stop()

	logger.Printf("Wiregress %s 启动", version.String())
	fmt.Fprintf(os.Stderr, "配置文件: %s\n", *cfgPath)
	if set.Password == "" {
		fmt.Fprintln(os.Stderr, "认证: 关闭")
	} else {
		fmt.Fprintf(os.Stderr, "用户名: %s\n", set.Username)
		if *showPass {
			fmt.Fprintf(os.Stderr, "密码: %s\n", set.Password)
		} else {
			fmt.Fprintln(os.Stderr, "密码: （已隐藏，使用 -show-password 显示）")
		}
	}
	fmt.Fprintf(os.Stderr, "监听: %v\n", svc.Status().Listen)
	if a := svc.Status().AdminListen; len(a) > 0 {
		fmt.Fprintf(os.Stderr, "远程管理: %v\n", a)
	}
	if f := svc.Status().FTP.Listen; len(f) > 0 {
		fmt.Fprintf(os.Stderr, "FTP: %v\n", f)
	}
	fmt.Fprintln(os.Stderr, "按 Ctrl+C 退出")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	var timeout <-chan time.Time
	if *duration > 0 {
		timeout = time.After(*duration)
	}
	select {
	case <-sig:
	case <-timeout:
	}
	return nil
}
