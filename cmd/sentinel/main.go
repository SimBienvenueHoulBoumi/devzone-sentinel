package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/api"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	logger.Info("starting devzone-sentinel", "version", version)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "err", err)
		os.Exit(1)
	}

	restCfg, err := rest.InClusterConfig()
	if err != nil {
		logger.Error("failed to load in-cluster kubernetes config", "err", err)
		os.Exit(1)
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		logger.Error("failed to create kubernetes client", "err", err)
		os.Exit(1)
	}

	store := watch.NewStore()
	watcher := watch.NewWatcher(client, store, cfg.NotReadyAfter)
	history := repair.NewHistory(500)
	restarter := repair.NewKubeRestarter(client)
	recorder := repair.NewKubeEventRecorder(client)
	ownNamespace := os.Getenv("POD_NAMESPACE")
	rep := repair.NewRepairer(store, history, restarter, recorder, cfg, ownNamespace)

	handler := api.NewHandler(store, history, links.NewIngressLinkSource(watcher.IngressLister()), cfg.GroupsHeader)
	srv := &http.Server{Addr: cfg.ListenAddr, Handler: handler}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	transitions := watcher.Subscribe()
	go func() {
		logger.Info("starting watcher")
		if err := watcher.Run(ctx); err != nil {
			logger.Error("watcher stopped with error", "err", err)
			cancel()
		}
	}()
	go rep.Run(ctx, transitions)

	go func() {
		logger.Info("starting http server", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("http server error", "err", err)
			cancel()
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	<-sigCh
	logger.Info("shutdown requested")
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http server shutdown error", "err", err)
	}
}
