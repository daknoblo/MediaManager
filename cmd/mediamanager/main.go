// Command mediamanager connects to Jellyfin servers, compares their libraries
// against TMDB and reports missing seasons, episodes and movie-collection
// entries through a web UI protected by Cloudflare Access.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // embed the timezone database so TZ works on any base image

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
	"github.com/daknoblo/MediaManager/internal/refresher"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/server"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/version"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-healthcheck" || os.Args[1] == "healthcheck") {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// healthcheck performs a local request to /healthz and returns a process exit
// code. It is used as the container HEALTHCHECK command (the distroless image
// has no shell or curl).
func healthcheck() int {
	addr := envDefault("MM_ADDR", ":8080")
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		port = "8080"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func run() error {
	// Logging: structured stdout output plus an in-memory ring buffer for the UI.
	// The level is held in an slog.LevelVar so it can be changed at runtime from
	// the settings page.
	logBuf := logbuf.New(300)
	levelVar := new(slog.LevelVar)
	levelVar.Set(slog.LevelInfo)
	base := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: levelVar})
	logger := slog.New(logbuf.NewHandler(base, logBuf))
	slog.SetDefault(logger)

	logger.Info("starting MediaManager", "version", version.Get().String())

	dataDir := config.DataDir()

	st, err := store.Open(filepath.Join(dataDir, config.DatabaseFileName))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	cfg, err := config.LoadStore(dataDir, st)
	if err != nil {
		return err
	}
	// Apply the configured log level (overrides the startup default).
	levelVar.Set(config.ParseLogLevel(cfg.Get().LogLevel))
	logger.Info("configuration loaded", "dataDir", dataDir, "logLevel", cfg.Get().LogLevel)
	if cfg.KeyCreated() {
		logger.Info("generated a new encryption key", "keyFile", cfg.KeyPath())
	}
	if cfg.KeysUnreadable() {
		logger.Warn("stored API keys could not be decrypted with the current encryption key; re-enter them on the settings page",
			"keyFile", cfg.KeyPath())
	}

	if err := reset.New(cfg, st).Recover(context.Background()); err != nil {
		return err
	}
	levelVar.Set(config.ParseLogLevel(cfg.Get().LogLevel))

	catalog, err := i18n.Load()
	if err != nil {
		return err
	}

	activities := activity.New()
	sched := scheduler.New(cfg, st, logger, activities)
	suggestSvc := suggest.New(cfg, st, logger, activities)
	defer suggestSvc.Close()
	ref := refresher.New(cfg, st, logger, activities)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var workers sync.WaitGroup
	workers.Add(3)
	go func() { defer workers.Done(); sched.Run(ctx) }()
	go func() { defer workers.Done(); ref.Run(ctx) }()
	go func() { defer workers.Done(); suggestSvc.Run(ctx) }()
	defer func() { stop(); workers.Wait() }()

	srv := server.New(cfg, st, sched, suggestSvc, logBuf, catalog, logger, levelVar, activities).WithRefresher(ref)
	httpServer := &http.Server{
		Addr:              envDefault("MM_ADDR", ":8080"),
		Handler:           srv.Handler(),
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
