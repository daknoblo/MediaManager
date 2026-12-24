// Command mediamanager connects to Jellyfin servers, compares their libraries
// against TMDB and reports missing seasons, episodes and movie-collection
// entries through a web UI protected by Cloudflare Access.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // embed the timezone database so TZ works on any base image

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/api"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/planning/suggest"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/refresher"
	"github.com/daknoblo/MediaManager/internal/reset"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/server"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/version"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

const usage = `usage:
  mediamanager               start the server
  mediamanager healthcheck   check the running server
  mediamanager version       print the version
` + userUsage

func main() {
	command := ""
	if len(os.Args) > 1 {
		command = strings.TrimLeft(os.Args[1], "-")
	}
	switch command {
	case "":
		if err := run(); err != nil {
			slog.Error("fatal", "err", err)
			os.Exit(1)
		}
	case "healthcheck":
		os.Exit(healthcheck())
	case "version":
		fmt.Println(version.Get().String())
	case "user":
		if err := userCommand(context.Background(), config.DataDir(), os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "mediamanager:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

// healthcheck performs a local request to /healthz and returns a process exit
// code. It is used as the container HEALTHCHECK command.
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
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}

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

	access, sign, err := setupAccess(context.Background(), st, logger)
	if err != nil {
		return err
	}
	answerBytes, err := answerLimit(os.Getenv("MM_API_MAX_BYTES"))
	if err != nil {
		return err
	}

	activities := activity.New()
	sched := scheduler.New(cfg, st, logger, activities)
	suggestSvc := suggest.New(cfg, st, logger, activities)
	defer suggestSvc.Close()
	model := titles.New(cfg, st, logger)
	queue := tasks.New(st, cfg.Gate(), logger)
	lib := library.New(cfg, st, model, logger)
	ref := refresher.New(cfg, st, model, queue, logger, activities)

	language := ai.New(cfg, foundry.IdentityFromEnv(os.Getenv), logger)
	plan := planning.New(cfg, st, model, lib, queue, logger).WithAI(language)

	mediaDir := envDefault("MM_MEDIA_DIR", "/data")
	reader := disk.New(mediaDir)
	files := inventory.New(cfg, st, reader, probe.New(), model, lib, language, queue, logger, sched.Recompute)
	lib.WithFiles(files)
	if err := files.Refresh(context.Background()); err != nil {
		logger.Error("media folders do not count as library until the next scan", "err", err)
	}

	wish := wishes.New(st, plan, lib, logger)
	effects := fileops.New(cfg)
	changes := fileops.NewFiles(effects, st, mediaDir, queue, access.Audit, logger)
	acquire := acquisition.New(cfg, st, effects, model, lib, files, wish, queue, logger).WithMedia(changes)
	sorter := sorting.New(sorting.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Changes: changes, Effects: effects, Titles: model, Downloads: acquire, AI: language, Queue: queue, Log: logger, Reread: sched.TriggerSource})
	acquire.OnArrival(sorter.Wake)
	acquire.OnSafety(func(ctx context.Context) {
		if err := changes.Nudge(ctx); err != nil {
			logger.Error("waiting changes of files could not be continued", "err", err)
		}
		sorter.Wake()
	})
	if err := sorter.Resume(context.Background()); err != nil {
		return err
	}

	ways := chain.New(chain.Parts{Acquisition: acquire, Sorting: sorter, Files: files, Library: lib, Titles: model, Wishes: wish, Changes: changes})

	services := server.Services{
		Files:       files,
		Library:     lib,
		Planning:    plan,
		AI:          language,
		History:     history.New(cfg, st, model, lib, queue, logger, plan.RefreshSuggestions),
		Wishes:      wish,
		Acquisition: acquire,
		Sorting:     sorter,
		Changes:     changes,
		Chain:       ways,
		Tasks:       queue,
		Resets:      reset.New(cfg, st),
		Scheduler:   sched,
		Suggest:     suggestSvc,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var workers sync.WaitGroup
	workers.Add(5)
	go func() { defer workers.Done(); sorter.Run(ctx) }()
	go func() { defer workers.Done(); acquire.Run(ctx) }()
	go func() { defer workers.Done(); sched.Run(ctx) }()
	go func() { defer workers.Done(); queue.Run(ctx) }()
	go func() { defer workers.Done(); suggestSvc.Run(ctx) }()
	defer func() { stop(); workers.Wait() }()

	srv := server.New(cfg, services, logBuf, catalog, logger, levelVar, activities).WithRefresher(ref).WithAccess(access)
	httpServer := &http.Server{
		Addr:              sign.ListenAddr,
		Handler:           srv.Handler(),
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		MaxHeaderBytes:    64 << 10,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	programs := agent.New(agent.Services{Acquisition: acquire, Files: files, Sorting: sorter, Changes: changes, Chain: ways, Library: lib, Planning: plan, Wishes: wish, Scheduler: sched, Config: cfg}, access.Audit, logger, answerBytes)
	apiServer := api.Listen(sign.ProgramAddr, api.New(api.Options{Accounts: access.Gate.Accounts, Hosts: access.Gate.Hosts, Agent: programs, Audit: access.Audit, Log: logger}), logger)

	errCh := make(chan error, 2)
	for name, s := range map[string]*http.Server{"http server listening": httpServer, "entrance for programs listening": apiServer} {
		go func() {
			logger.Info(name, "addr", s.Addr)
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(httpServer.Shutdown(shutdownCtx), apiServer.Shutdown(shutdownCtx))
}

// answerLimit reads the size of the longest answer for a program.
func answerLimit(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return agent.DefaultMaxBytes, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 16<<10 || n > 64<<20 {
		return 0, fmt.Errorf("MM_API_MAX_BYTES has to be between 16384 and 67108864, not %q", value)
	}
	return n, nil
}

// setupAccess builds sign-in from the environment and returns it with the addresses
// to listen on. With an incomplete configuration only the setup page is served.
func setupAccess(ctx context.Context, st *store.Store, logger *slog.Logger) (*server.Access, auth.Config, error) {
	cfg, err := auth.ConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, cfg, err
	}
	trail := audit.New(st, logger)
	accounts := auth.NewAccounts(st, trail)
	if cfg.AdminEmail != "" {
		if err := accounts.EnsureAdmin(ctx, cfg.AdminEmail); err != nil {
			return nil, cfg, err
		}
	} else if cfg.Mode == auth.ModeAccess {
		users, err := accounts.List(ctx)
		if err != nil {
			return nil, cfg, err
		}
		hasAdmin := false
		for _, u := range users {
			hasAdmin = hasAdmin || u.Can(domain.Users) && u.Role.Builtin == domain.BuiltinAdmin
		}
		if !hasAdmin && !slices.Contains(cfg.Problems, "MM_ADMIN_EMAIL") {
			cfg.Problems = append(cfg.Problems, "MM_ADMIN_EMAIL")
		}
	}
	gate := &auth.Gate{
		Accounts: accounts,
		Hosts:    auth.NewHosts(cfg.AllowedHosts, cfg.Mode == auth.ModeDev),
		Mode:     cfg.Mode,
		Problems: cfg.Problems,
	}
	switch {
	case cfg.Mode == auth.ModeDev:
		if err := accounts.EnsureDevUser(ctx, cfg.DevEmail, cfg.DevRole); err != nil {
			return nil, cfg, err
		}
		gate.Authenticator = auth.NewDev(cfg.DevEmail)
		logger.Warn("development sign-in active: every local request is signed in", "user", cfg.DevEmail)
	case cfg.Ready() && len(cfg.Problems) == 0:
		gate.Authenticator = auth.NewAccess(cfg.Issuer, cfg.Audience)
	default:
		logger.Warn("sign-in is not configured; only the setup page is served", "missing", strings.Join(cfg.Problems, ", "))
	}
	return &server.Access{Gate: gate, Audit: trail}, cfg, nil
}

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
