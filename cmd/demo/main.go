// Command demo runs MediaManager with invented people, titles and files. Nothing leaves this
// computer: TMDB, SABnzbd and Prowlarr are imitated, and everything lies in a temporary
// directory. With -out it writes the pages as files and ends, otherwise it listens.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/daknoblo/MediaManager/cmd/internal/app"
	"github.com/daknoblo/MediaManager/cmd/internal/demodata"
	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/logbuf"
	"github.com/daknoblo/MediaManager/internal/server"
	"github.com/daknoblo/MediaManager/internal/store"
)

const admin = "admin@example.com"

// personCookie chooses whose pages are shown, by the address of an invented account.
const personCookie = "mm_demo_person"

// localeCookie chooses the language of that account.
const localeCookie = "mm_demo_locale"

func main() {
	out := flag.String("out", "", "write the pages into this new directory and end")
	listen := flag.String("listen", "127.0.0.1:8099", "address to listen on, on this computer")
	empty := flag.Bool("empty", false, "start without anything in it")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *out, *listen, *empty); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, out, listen string, empty bool) error {
	d, err := start(ctx, empty)
	if err != nil {
		return err
	}
	defer d.close()
	if out != "" {
		n, err := export(d.pages, d.offline, out, mostPages)
		if err == nil {
			fmt.Printf("demo: wrote %d pages to %s\n", n, out)
		}
		return err
	}
	if host, _, err := net.SplitHostPort(listen); err != nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("%q is not an address of this computer only; everybody who reaches it would be an administrator", listen)
	}
	s := &http.Server{Addr: listen, Handler: d.pages, ReadHeaderTimeout: 10 * time.Second}
	context.AfterFunc(ctx, func() { _ = s.Close() })
	fmt.Printf("demo: http://%s\n", listen)
	if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type demo struct {
	pages   http.Handler
	offline *demodata.Offline
	close   func()
}

// start puts the application together. Of the work in the background only the look at the
// imitated services runs, so what is shown stays as it is.
func start(ctx context.Context, empty bool) (_ *demo, err error) {
	dir, err := os.MkdirTemp("", "mediamanager-demo-")
	if err != nil {
		return nil, err
	}
	d := &demo{}
	closers := []func(){func() { _ = os.RemoveAll(dir) }}
	d.close = func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	defer func() {
		if err != nil {
			d.close()
		}
	}()
	data, files := filepath.Join(dir, "data"), filepath.Join(dir, "media")
	for _, at := range []string{data, files} {
		if err := os.Mkdir(at, 0o700); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(data, config.DatabaseFileName)
	st, err := store.Open(path)
	if err != nil {
		return nil, err
	}
	closers = append(closers, func() { _ = st.Close() })
	if !empty {
		if err := demodata.Seed(ctx, st, path, files); err != nil {
			return nil, err
		}
	}
	if d.offline, err = demodata.NewOffline(ctx, st); err != nil {
		return nil, err
	}
	before := http.DefaultTransport
	http.DefaultTransport = d.offline
	closers = append(closers, func() { http.DefaultTransport = before })
	if !empty {
		sab, prowlarr := services(files)
		at, stop, err := serve(sab)
		if err != nil {
			return nil, err
		}
		closers = append(closers, stop, prowlarr.Close)
		if err := demodata.Live(ctx, st, data, files, config.ServiceSettings{URL: at, APIKey: fakes.SABKey}, config.ServiceSettings{URL: prowlarr.URL, APIKey: fakes.ProwlarrKey}); err != nil {
			return nil, err
		}
	}

	entries := logbuf.New(300)
	application, err := app.New(app.Options{DataDir: data, MediaDir: files, AnswerBytes: agent.DefaultMaxBytes, Entries: entries, Level: new(slog.LevelVar), Prober: demodata.Prober{},
		Log: slog.New(logbuf.NewHandler(slog.NewTextHandler(io.Discard, nil), entries)), Access: access})
	if err != nil {
		return nil, err
	}
	closers = append(closers, func() { _ = application.Close() })
	watching, end := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() { application.Watch(watching); close(watched) }()
	closers = append(closers, func() { end(); <-watched })
	d.pages = d.offline.Pages(application.Pages, strings.NewReplacer(files, "/data", data, "/appdata"))
	return d, nil
}

// person signs everybody on this computer in, as whoever the cookie names and with the
// language another one names.
type person struct {
	accounts *auth.Accounts
	store    *store.Store
}

func (p person) Authenticate(r *http.Request) (auth.Identity, error) {
	email := admin
	if c, err := r.Cookie(personCookie); err == nil && strings.HasSuffix(c.Value, "@example.com") {
		email = c.Value
	}
	if c, err := r.Cookie(localeCookie); err == nil {
		if u, err := p.store.UserByEmail(r.Context(), email); err == nil && u.Locale != c.Value {
			if err := p.accounts.SetLocale(r.Context(), u.ID, c.Value); err != nil {
				return auth.Identity{}, err
			}
		}
	}
	return auth.NewDev(email).Authenticate(r)
}

func access(st *store.Store) (*server.Access, error) {
	trail := audit.New(st, nil)
	accounts := auth.NewAccounts(st, trail)
	if err := accounts.EnsureAdmin(context.Background(), admin); err != nil {
		return nil, err
	}
	return &server.Access{Audit: trail, Gate: &auth.Gate{Accounts: accounts, Authenticator: person{accounts, st}, Mode: auth.ModeDev, Hosts: auth.NewHosts(nil, true)}}, nil
}

// services imitates SABnzbd and Prowlarr.
func services(media string) (*fakes.SAB, *fakes.Prowlarr) {
	sab := fakes.NewSAB()
	sab.Root, sab.Categories[config.DefaultCategory] = media, media+"/downloads"
	sab.Queue = []*fakes.Job{
		{ID: "demo-1", Name: "Winterlight.2011.German.DL.1080p.WEB.x265-FAKE", Category: "movies", Status: "Downloading", Priority: "Normal", MB: 4300, Left: 1700},
		{ID: "demo-2", Name: "Copper.Sky.S01E07.1080p.WEB.x265-FAKE", Category: "*", Status: "Queued", Priority: "Normal", MB: 1200, Left: 1200},
	}
	sab.History = []*fakes.Job{{ID: "demo-3", Name: "Copper.Sky.S01E06.1080p.WEB.x265-FAKE", Category: "*", Status: "Completed", Storage: "/data/downloads/Copper.Sky.S01E06.1080p.WEB.x265-FAKE", MB: 1200}}
	return sab, fakes.NewProwlarr(
		&fakes.Indexer{ID: 1, Name: "Example One", Movie: []string{"q", "tmdbId"}, TV: []string{"q", "season", "ep", "tvdbId"}, QueryLimit: 100, GrabLimit: 20, Queries: 32, Grabs: 3},
		&fakes.Indexer{ID: 2, Name: "Example Two", Movie: []string{"q"}, TV: []string{"q"}, QueryLimit: 25, GrabLimit: 5, Queries: 21, Grabs: 5})
}

func serve(h http.Handler) (address string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.Serve(l) }()
	return "http://" + l.Addr().String(), func() { _ = s.Close() }, nil
}
