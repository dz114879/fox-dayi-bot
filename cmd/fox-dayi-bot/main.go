// Command fox-dayi-bot runs Fox v2 and the isolated rehearsal.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/rehearsal"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	path := flag.String("config", "config.toml", "TOML 配置路径")
	permissions := flag.Bool("check-permissions", false, "使用 Discord 只读接口核对配置的身份组和频道权限")
	check := flag.Bool("check", false, "离线校验配置，创建或核对本地 SQLite 数据库")
	stagePath := flag.String("stage-hosts", "", "离线迁移工具专用，创建新暂存库")
	verifyPath := flag.String("verify-stage", "", "离线迁移工具专用，核对暂存库")
	demo := flag.Bool("demo", false, "在临时库运行完整离线演练")
	version := flag.Bool("version", false, "查看版本与构建信息")
	seed := flag.String("notice-file", "", "离线预览整理后的 JSON 文案")
	confirm := flag.Bool("init-notices", false, "与 -notice-file 同用，确认一次性导入")
	flag.Parse()
	modes := 0
	for _, used := range []bool{*seed != "", *demo, *permissions, *check, *stagePath != "", *verifyPath != "", *version} {
		if used {
			modes++
		}
	}
	if *confirm && *seed == "" || flag.NArg() != 0 || modes > 1 {
		flag.Usage()
		os.Exit(2)
	}
	if *version {
		fmt.Println(ops.BuildDetails())
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *seed != "" {
		if err := initializeNotices(ctx, *path, *seed, *confirm, os.Stdout); err != nil {
			slog.Error("文案初始化命令异常", "reason", err.Error())
			os.Exit(1)
		}
		return
	}
	if *permissions {
		if err := permissionCheck(ctx, *path, os.Getenv("DISCORD_BOT_TOKEN")); err != nil {
			slog.Error("权限检查未通过", "reason", err.Error())
			os.Exit(1)
		}
		return
	}
	if *demo {
		if err := rehearsal.Run(ctx, os.Stdout); err != nil {
			slog.Error("离线演练失败", "reason", err.Error())
			os.Exit(1)
		}
		return
	}
	if *stagePath != "" || *verifyPath != "" {
		var err error
		if *stagePath != "" {
			err = stage(ctx, *stagePath, os.Stdin, os.Stdout)
		} else {
			err = verifyStage(ctx, *verifyPath, os.Stdout)
		}
		if err != nil {
			slog.Error("暂存库准备或校验失败")
			os.Exit(1)
		}
		return
	}
	var alerts *ops.Hub
	if !*check {
		alerts = ops.New(ops.Webhook(os.Getenv("FOX_ALERT_WEBHOOK"), nil))
	}
	err := run(ctx, *path, *check, os.Getenv("DISCORD_BOT_TOKEN"), func(ctx context.Context, cfg *config.Config, store *catalog.Store, token string) error {
		service := newService(cfg)
		service.alerts = alerts
		return service.serve(ctx, store, token)
	})
	if err != nil {
		alerts.Emit(ops.Startup, 0)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	alerts.Close(closeCtx)
	cancel()
	if err != nil {
		slog.Error("Fox 启动或运行失败", "reason", err.Error())
		os.Exit(1)
	}
}

type connector func(context.Context, *config.Config, *catalog.Store, string) error

// No client is created until both non-secret settings and local storage pass.
func run(ctx context.Context, path string, check bool, token string, start connector) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if cfg.OCR.Enabled {
		if _, err := exec.LookPath(cfg.OCR.Executable); err != nil {
			return errors.New("请检查 ocr.executable 或关闭 OCR")
		}
	}
	if !check && (strings.TrimSpace(token) == "" || strings.ContainsAny(token, " \t\n\r")) {
		return errors.New("请通过环境变量 DISCORD_BOT_TOKEN 提供凭据")
	}
	dbCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	store, err := catalog.Open(dbCtx, cfg.Database)
	cancel()
	if err != nil {
		return err
	}
	defer store.Close()
	if cfg.Workflows.Moderation {
		if err := moderation.Ready(ctx, store.DB()); err != nil {
			return err
		}
	}
	good, bad, err := store.Counts(ctx)
	if err != nil {
		return errors.New("SQLite 速查表读取失败")
	}
	if check {
		slog.Info("离线检查通过", "guilds", len(cfg.Guilds), "wiki_limit", cfg.Wiki.Limit, "hosts", good+bad, "broadcast", cfg.Workflows.Broadcast, "moderation", cfg.Workflows.Moderation, "enforce_residency", cfg.Enforce)
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	return start(ctx, cfg, store, token)
}
