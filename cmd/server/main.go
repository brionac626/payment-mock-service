package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/brionac626/payment-mock-service/internal/config"
	"github.com/brionac626/payment-mock-service/internal/httpapi"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/provider/stripecompat"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/memory"
	"github.com/brionac626/payment-mock-service/internal/store/postgres"
	"github.com/brionac626/payment-mock-service/internal/store/sqlite"
	"github.com/brionac626/payment-mock-service/internal/webhook"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})).
		With("service", "payment-mock-service")

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := openStore(ctx, cfg)
	if err != nil {
		logger.Error("failed to initialize storage", "driver", cfg.StorageDriver, "error", err)
		os.Exit(1)
	}
	defer func() {
		if err := st.Close(); err != nil {
			logger.Error("failed to close storage", "error", err)
		}
	}()

	for _, m := range cfg.Merchants {
		if err := st.UpsertMerchant(ctx, m); err != nil {
			logger.Error("failed to seed merchant", "merchant_id", m.ID, "error", err)
			os.Exit(1)
		}
	}

	reg := provider.NewRegistry()
	reg.Register(standard.New())
	reg.Register(stripecompat.New())

	disp := webhook.NewDispatcher(st, reg, webhook.Config{
		RetryDelays:  cfg.WebhookRetryDelays,
		PollInterval: cfg.WebhookPollInterval,
		Logger:       logger,
	})

	svc := service.NewService(st, reg, disp, service.Config{
		PublicBaseURL: cfg.PublicBaseURL,
		MaxAttempts:   int32(len(cfg.WebhookRetryDelays) + 1),
		Logger:        logger,
	})

	go disp.Run(ctx)
	go svc.RunExpirySweeper(ctx, cfg.ExpirySweepInterval)

	e := httpapi.NewServer(svc, st, reg, httpapi.ServerConfig{
		ServiceVersion:              cfg.ServiceVersion,
		ProblemTypeBaseURL:          cfg.ProblemTypeBaseURL,
		CORSAllowedOrigins:          cfg.CORSAllowedOrigins,
		ConsoleAdminKey:             cfg.ConsoleAdminKey,
		ConsoleAllowUnauthenticated: cfg.ConsoleAllowUnauthenticated,
		Logger:                      logger,
	})

	addr := ":" + cfg.Port
	go func() {
		logger.Info("starting payment-mock-service",
			"addr", addr,
			"public_base_url", cfg.PublicBaseURL,
			"storage_driver", cfg.StorageDriver,
			"merchants", len(cfg.Merchants),
			"providers", reg.Names(),
		)
		if err := e.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Shutdown(shutdownCtx); err != nil {
		logger.Error("http shutdown error", "error", err)
	}
	svc.Close()
	logger.Info("payment-mock-service stopped")
}

func openStore(ctx context.Context, cfg config.Config) (store.Store, error) {
	switch cfg.StorageDriver {
	case config.DriverMemory:
		return memory.New(), nil
	case config.DriverSQLite:
		return sqlite.Open(ctx, cfg.SQLitePath)
	case config.DriverPostgres:
		return postgres.Open(ctx, cfg.DatabaseURL)
	default:
		return nil, errors.New("unsupported storage driver: " + cfg.StorageDriver)
	}
}
