package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/mojimusi/UWatch/internal/api"
	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/service"
	"github.com/mojimusi/UWatch/internal/store"
	"github.com/mojimusi/UWatch/internal/tgbot"
)

func main() {
	cfgPath := flag.String("config", os.Getenv("UWATCH_CONFIG"), "YAML 配置文件路径（留空则使用默认配置）")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logger.Error("加载配置失败", "error", err)
		os.Exit(1)
	}

	st, err := store.Open(cfg.Database.Path)
	if err != nil {
		logger.Error("初始化 SQLite 存储失败", "path", cfg.Database.Path, "error", err)
		os.Exit(1)
	}
	defer st.Close()

	if err := st.SeedFromConfig(context.Background(), cfg); err != nil {
		logger.Error("同步初始平台与地址池配置失败", "error", err)
		os.Exit(1)
	}

	orderSvc := service.NewOrderService(cfg, st, logger)

	// 先构建 Bot 壳，再分别注入 webhookWorker / chainMgr，保持单进程内零循环耦合
	var bot *tgbot.Bot
	alertFn := func(chainName, poolName, providerName, reason string) {
		logger.Warn("RPC 节点限流熔断", "chain", chainName, "pool", poolName, "provider", providerName, "reason", reason)
		if bot != nil {
			bot.HandleRateLimitAlert(chainName, poolName, providerName, reason)
		}
	}

	chainMgr := chain.NewManager(cfg, st, orderSvc.HandleObservedTransfers, nil, alertFn, logger)
	orderSvc.SetChainManager(chainMgr)

	webhookWorker := service.NewWebhookWorker(st, nil, nil, logger)
	bot = tgbot.NewBot(cfg, st, orderSvc, chainMgr, webhookWorker, nil, logger)
	if bot.Enabled() {
		orderSvc.SetNotifier(bot)
		webhookWorker.SetNotifier(bot)
	}
	orderSvc.SetWebhookWakeup(webhookWorker.WakeUp)

	apiServer := api.NewServer(cfg, st, orderSvc, chainMgr, logger)
	httpSrv := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var bgWG sync.WaitGroup
	chainMgr.Start(ctx)

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		webhookWorker.RunLoop(ctx)
	}()

	if bot.Enabled() {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			bot.RunLoop(ctx)
		}()
	}

	go func() {
		logger.Info("UWatch HTTP 服务已启动",
			"listen", cfg.Server.Listen,
			"public_base_url", cfg.Server.PublicBaseURL,
			"checkout_enabled", cfg.Checkout.Enabled,
			"bepusdt_compat", cfg.Server.EnableBEpusdt,
			"tg_bot_enabled", bot.Enabled(),
		)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("HTTP 服务异常退出", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("收到退出信号，正在优雅关闭服务...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	chainMgr.Wait()
	bgWG.Wait()
	logger.Info("UWatch 已优雅退出")
}
