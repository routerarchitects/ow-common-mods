package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/routerarchitects/ow-common-mods/servicediscovery"
	"github.com/routerarchitects/ra-common-mods/logger"
)

type Config struct {
	Log       logger.Config
	Kafka     servicediscovery.KafkaConfig
	Discovery servicediscovery.Config
}

func main() {
	os.Exit(run())
}

func run() int {
	var cfg Config
	if err := env.Parse(&cfg); err != nil {
		slog.Error("invalid discovery environment", "error_code", "environment_parse_failed")
		return 1
	}
	appLog, shutdown, err := logger.Init(cfg.Log)
	if err != nil {
		slog.Error("logger initialization failed", "error_code", "logger_initialization_failed")
		return 1
	}
	defer shutdown()

	discovery, err := servicediscovery.New(cfg.Discovery, cfg.Kafka, logger.Subsystem("service-discovery"))
	if err != nil {
		return 1
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	startErr := discovery.Start(ctx)
	if startErr == nil {
		observe(ctx, appLog, discovery)
	}

	stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := discovery.Stop(stopCtx); err != nil {
		appLog.Error("discovery shutdown failed or is still in progress", "error_code", "shutdown_incomplete")
		return 1
	}
	if startErr != nil || discovery.Health().State == servicediscovery.StateFailed {
		return 1
	}
	return 0
}

func observe(ctx context.Context, log *slog.Logger, discovery *servicediscovery.Discovery) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var wasReady bool

	for {
		select {
		case <-ctx.Done():
			return
		case <-discovery.Done():
			return
		case <-ticker.C:
			health := discovery.Health()
			if health.Ready != wasReady {
				log.Info("discovery readiness changed", "ready", health.Ready, "state", health.State)
				wasReady = health.Ready
			}
			if !health.Ready {
				continue
			}
			if peer := discovery.Store().GetServiceInstances("owanalytics"); peer != nil {
				log.Debug("selected discovery peer", "service_type", peer.Type, "instance_id", peer.ID)
			}
		}
	}
}
