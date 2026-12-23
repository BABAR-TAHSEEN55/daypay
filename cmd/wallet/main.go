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

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/config"
	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/httpx"
	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/logging"
	postgres "github.com/BABAR-TAHSEEN55/daypay/internal/platform/postgres"
	"github.com/BABAR-TAHSEEN55/daypay/internal/wallet"
)

// Version is stamped
var version = "dev"

func main() {
	cfg, err := loadConfig(config.New(os.LookupEnv))
	if err != nil {
		slog.Error("load config", "err", err)
		os.Exit(1)
	}

	logger := logging.New(os.Stdout, logging.Options{
		Service: "wallet",
		Version: version,
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
	})

	slog.SetDefault(logger)

	logger.Info("starting", "env", cfg.Env, "log_level", cfg.LogLevel.String())

	pool, err := postgres.NewPool(context.Background(), cfg.DBURL, int32(cfg.DbMaxConnx))
	if err != nil {
		logger.Error("connect to postgres", "err", err)
		os.Exit(1)
	}

	logger.Info("connected to postgres", "max_conns", pool.Config().MaxConns)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "OK"})
	})
	// Testing endpoint for slow response testing
	// mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
	// 	time.Sleep(5 * time.Second)
	// 	w.Write([]byte("done\n"))
	// })

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second*2)
		defer cancel()

		if err := pool.Ping(ctx); err != nil {
			logger.WarnContext(ctx, "not ready: database unreachable", "err", err)
			httpx.WriteJSON(w, r, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}

		httpx.WriteJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})

	svc := wallet.NewService(wallet.NewStore(pool))
	wallet.NewHandler(svc).Register(mux)
	// Creating the service
	mux.HandleFunc("/", httpx.NotFound)

	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
		panic("Debug: Something broke")
	})
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.Chain(mux, httpx.Recover(logger), httpx.AccessLog(logger), httpx.RequestID),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// Root context for the application
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveFailed := false
	go func() {
		logger.Info("Wallet service listening", "addr", server.Addr)
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("Server error", "error", err)
			serveFailed = true
			stop()
		}
	}()
	<-ctx.Done()
	logger.Info("Shutting down gracefully")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutDownInterval)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("Shutdown error", "error", err)
	}
	pool.Close()
	logger.Info("Server stopped")
	if serveFailed {
		os.Exit(1)
	}
}
