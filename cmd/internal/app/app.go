// Package app puts the parts of MediaManager together. The command and the demo run the same
// application; they only differ in who may sign in and what is around them.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/api"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/clearing"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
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
	"github.com/daknoblo/MediaManager/internal/usage"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// Options are what an application is built from.
type Options struct {
	DataDir     string
	MediaDir    string
	Azure       foundry.Identity
	AnswerBytes int // longest answer for programs
	Log         *slog.Logger
	Entries     *logbuf.Buffer // shown on the page with the log
	Level       *slog.LevelVar
	Prober      inventory.Prober // ffprobe if empty
	// Access decides who may do what, once the database is open.
	Access func(st *store.Store) (*server.Access, error)
}

// App is an application that is ready to run.
type App struct {
	Pages    http.Handler // for people
	Programs http.Handler // on a port of its own

	st    *store.Store
	watch func(context.Context)
	runs  []func(context.Context)
	stop  func()
}

// New opens the database, brings it up to date and builds everything on top of it.
func New(o Options) (_ *App, err error) {
	logger := o.Log
	dataDir := o.DataDir
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	st, err := store.Open(filepath.Join(dataDir, config.DatabaseFileName))
	if err != nil {
		return nil, err
	}
	sweepUploads(dataDir, logger)
	defer func() {
		if err != nil {
			_ = st.Close()
		}
	}()
	cfg, err := config.LoadStore(dataDir, st)
	if err != nil {
		return nil, err
	}
	// Apply the configured log level (overrides the startup default).
	o.Level.Set(config.ParseLogLevel(cfg.Get().LogLevel))
	logger.Info("configuration loaded", "dataDir", dataDir, "logLevel", cfg.Get().LogLevel)
	if cfg.KeyCreated() {
		logger.Info("generated a new encryption key", "keyFile", cfg.KeyPath())
	}
	if cfg.KeysUnreadable() {
		logger.Warn("stored API keys could not be decrypted with the current encryption key; re-enter them on the settings page",
			"keyFile", cfg.KeyPath())
	}

	if err := reset.New(cfg, st).Recover(context.Background()); err != nil {
		return nil, err
	}
	o.Level.Set(config.ParseLogLevel(cfg.Get().LogLevel))

	catalog, err := i18n.Load()
	if err != nil {
		return nil, err
	}

	access, err := o.Access(st)
	if err != nil {
		return nil, err
	}

	activities := activity.New()
	sched := scheduler.New(cfg, st, logger, activities)
	suggestSvc := suggest.New(cfg, st, logger, activities)
	model := titles.New(cfg, st, logger)
	queue := tasks.New(st, cfg.Gate(), logger)
	lib := library.New(cfg, st, model, logger)
	ref := refresher.New(cfg, st, model, queue, logger, activities)

	language := ai.New(cfg, o.Azure, logger)
	plan := planning.New(cfg, st, model, lib, queue, logger).WithAI(language)

	mediaDir := o.MediaDir
	reader := disk.New(mediaDir)
	if o.Prober == nil {
		o.Prober = probe.New()
	}
	files := inventory.New(cfg, st, reader, o.Prober, model, lib, language, queue, logger, sched.Recompute)
	lib.WithFiles(files)
	if err := files.Refresh(context.Background()); err != nil {
		logger.Error("media folders do not count as library until the next scan", "err", err)
	}

	wish := wishes.New(st, plan, lib, logger)
	effects := fileops.New(cfg)
	changes := fileops.NewFiles(effects, st, mediaDir, queue, access.Audit, logger)
	acquire := acquisition.New(cfg, st, effects, model, lib, files, wish, queue, logger).WithMedia(changes).WithAI(language)
	sorter := sorting.New(sorting.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Changes: changes, Effects: effects, Titles: model, Downloads: acquire, AI: language, Queue: queue, Log: logger, Reread: sched.TriggerSource})
	acquire.OnArrival(sorter.Wake)
	acquire.OnSafety(func(ctx context.Context) {
		if err := changes.Nudge(ctx); err != nil {
			logger.Error("waiting changes of files could not be continued", "err", err)
		}
		sorter.Wake()
	})
	if err := sorter.Resume(context.Background()); err != nil {
		return nil, err
	}

	files.WithAlternatives(acquire.Alternatives)

	ways := chain.New(chain.Parts{Acquisition: acquire, Sorting: sorter, Files: files, Library: lib, Titles: model, Wishes: wish, Changes: changes})

	clear := clearing.New(clearing.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Library: lib, Changes: changes, Acquisition: acquire, Sorting: sorter, Log: logger})

	if err := clear.Settle(context.Background()); err != nil {
		return nil, err
	}

	services := server.Services{
		Clearing:    clear,
		Usage:       usage.New(st, files, changes, reader, queue, logger),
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

	srv := server.New(cfg, services, o.Entries, catalog, logger, o.Level, activities).WithRefresher(ref).WithAccess(access)
	programs := agent.New(agent.Services{Acquisition: acquire, Files: files, Sorting: sorter, Changes: changes, Chain: ways, Library: lib, Planning: plan, Wishes: wish, Scheduler: sched, Config: cfg}, access.Audit, logger, o.AnswerBytes)
	return &App{
		Pages:    srv.Handler(),
		Programs: api.New(api.Options{Accounts: access.Gate.Accounts, Hosts: access.Gate.Hosts, Agent: programs, Audit: access.Audit, Log: logger}),
		st:       st,
		watch:    acquire.Run,
		runs:     []func(context.Context){sorter.Run, acquire.Run, sched.Run, queue.Run, suggestSvc.Run, func(ctx context.Context) { wish.Run(ctx, cfg.Gate()) }},
		stop:     suggestSvc.Close,
	}, nil
}

// Run does the work in the background until ctx is cancelled and everything has come to an
// end.
func (a *App) Run(ctx context.Context) {
	var workers sync.WaitGroup
	for _, run := range a.runs {
		workers.Go(func() { run(ctx) })
	}
	workers.Wait()
}

// Watch only keeps up with SABnzbd and Prowlarr until ctx is cancelled, for who wants
// everything else to stay as it is. It is part of Run.
func (a *App) Watch(ctx context.Context) { a.watch(ctx) }

// Close ends the application. Nothing may run any more.
func (a *App) Close() error {
	a.stop()
	return a.st.Close()
}

// leftUpload are the names the standard library gives to temporary files and directories.
var leftUpload = regexp.MustCompile(`^(import|multipart)-[0-9]+$`)

// sweepUploads deletes copies of uploaded files that were left when the application was stopped
// while it was reading them. They can contain the keys of other programs.
func sweepUploads(dataDir string, log *slog.Logger) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		log.Warn("left uploads cannot be looked for", "err", err)
		return
	}
	for _, e := range entries {
		if leftUpload.MatchString(e.Name()) {
			if err := os.RemoveAll(filepath.Join(dataDir, e.Name())); err != nil {
				log.Warn("a left upload cannot be deleted", "err", err)
			}
		}
	}
}
