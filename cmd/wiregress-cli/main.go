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
	cfgPath := flag.String("config", def, "path to config.json")
	importFile := flag.String("import", "", "import a wg-quick config file into config.json before starting")
	withWeb := flag.Bool("web", false, "also start the local web UI and print its URL")
	showPass := flag.Bool("show-password", false, "print the proxy password to stderr")
	logFile := flag.String("log", "", "log file path (default: stderr only)")
	duration := flag.Duration("duration", 0, "exit after the given duration (0 means run until interrupted)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("Wiregress", version.String())
		return nil
	}

	if *cfgPath == def {
		// 默认路径下，从旧版 wgproxy 目录迁移配置（不删除旧目录）。
		if res, err := platform.MigrateLegacy(filepath.Dir(def)); err != nil {
			fmt.Fprintln(os.Stderr, "failed to migrate legacy config:", err)
		} else if res.ConfigCopied {
			fmt.Fprintf(os.Stderr, "migrated legacy wgproxy config: %s -> %s\n", res.From, res.To)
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
			fmt.Fprintln(os.Stderr, "cannot determine executable directory, skipping sidecar config:", err)
		} else {
			sidecar, sidecarErr = config.ImportSidecar(exeDir, set)
			for _, sk := range sidecar.Skipped {
				fmt.Fprintf(os.Stderr, "sidecar config %s is invalid, skipped: %s\n", filepath.Base(sk.Path), sk.Reason)
			}
			switch {
			case sidecarErr != nil:
				fmt.Fprintln(os.Stderr, "sidecar config error:", sidecarErr)
			case sidecar.Found && sidecar.Imported:
				fmt.Fprintf(os.Stderr, "using sidecar config %s (changed, imported)\n", filepath.Base(sidecar.Path))
			case sidecar.Found:
				fmt.Fprintf(os.Stderr, "using sidecar config %s (unchanged, keeping local config)\n", filepath.Base(sidecar.Path))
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
		return fmt.Errorf("no WireGuard config found; import one with -import or pass -web to paste it in the web UI (%s)", *cfgPath)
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
		fmt.Fprintln(os.Stderr, "Web UI:", web.URL())
	}

	if err := app.Connect(); err != nil {
		return err
	}
	defer svc.Stop()

	logger.Printf("Wiregress %s started", version.String())
	fmt.Fprintf(os.Stderr, "Config file: %s\n", *cfgPath)
	if set.Password == "" {
		fmt.Fprintln(os.Stderr, "Auth: disabled")
	} else {
		fmt.Fprintf(os.Stderr, "Username: %s\n", set.Username)
		if *showPass {
			fmt.Fprintf(os.Stderr, "Password: %s\n", set.Password)
		} else {
			fmt.Fprintln(os.Stderr, "Password: (hidden, use -show-password to display)")
		}
	}
	fmt.Fprintf(os.Stderr, "Listen: %v\n", svc.Status().Listen)
	if a := svc.Status().AdminListen; len(a) > 0 {
		fmt.Fprintf(os.Stderr, "Remote admin: %v\n", a)
	}
	if f := svc.Status().FTP.Listen; len(f) > 0 {
		fmt.Fprintf(os.Stderr, "FTP: %v\n", f)
	}
	fmt.Fprintln(os.Stderr, "Press Ctrl+C to exit")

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
