# Development

## Run it locally

You need the Go version from [`go.mod`](../go.mod). Generated templates and CSS
are committed, so nothing else has to be installed to build.

```bash
make seed SEED_OUT=./appdata   # invented library, accounts, histories and wishes, no server needed
make run                       # http://127.0.0.1:8080
```

`make run` uses `MM_AUTH_MODE=dev`: every request is signed in as a test account
and the server refuses to listen on anything but a loopback address. To see the
interface as someone else:

```bash
MM_DEV_USER=user@example.com MM_DEV_ROLE=user make run            # user without modules
MM_DEV_USER=wisher@example.com MM_DEV_ROLE=user MM_DEV_MODULES=wish make run
MM_DEV_USER=waiting@example.com MM_DEV_ROLE=none make run         # waiting account
go run ./cmd/mediamanager                                         # setup page
```

### Demo and pictures

```bash
make demo                  # http://127.0.0.1:8099, everything filled
make demo OUT=dist/demo    # the same pages as files, in English and German
make screenshots           # docs/images; needs Node.js 22 and Chromium, Chrome or Edge
make layout-check          # same edges on every page, nothing sticks out or covers the menu
```

The demo is the real application in a temporary directory with the data of
`cmd/internal/demodata`. It imitates TMDB, SABnzbd and Prowlarr, refuses every request to another
computer and draws its posters itself, so nothing real can get into a picture. The cookie
`mm_demo_person` chooses the account, such as `user@example.com`, and `mm_demo_locale` the
language. Take the pictures again
after a change of the interface. Nothing publishes the demo or the pictures by itself.

## Change the interface

```bash
make tools      # once: downloads the Tailwind binary to ./bin
make generate   # after editing *.templ
make css        # after using new Tailwind classes
```

Commit the generated files; CI compares them. Texts live in
`internal/i18n/locales/en.json` and `de.json`, and every key belongs in both. The
content security policy forbids inline scripts and styles. The width of all pages is set once,
in `.page-shell` of `input.css`; pages have no width or outer margin of their own, which
`make layout-check` verifies.

## Check a change

```bash
make vet
make test                       # Go tests, browser script tests, release guards
golangci-lint run ./...         # style and package boundaries
docker build -t mediamanager-smoke:local .
bash scripts/container-smoke.sh
bash scripts/network-drive-test.sh   # Samba and the Linux client; needs the kernel module cifs
```

## Packages

| Package | Purpose |
| --- | --- |
| `cmd/mediamanager` | server, `healthcheck`, `user` commands |
| `cmd/container-init` | chooses the user, prepares `/appdata`, gives up root, starts the server |
| `cmd/seed`, `demo` | fill a database with invented data; show it, or write it as files |
| `cmd/fakes` | answers like SABnzbd and Prowlarr for development; loads nothing |
| `cmd/internal/app` | puts all parts together, for the server and the demo |
| `cmd/internal/demodata` | invented people, titles and files |
| `internal/domain` | users, modules, permissions, actors; no dependencies |
| `internal/store` | SQLite, numbered migrations |
| `internal/config`, `crypto` | settings and encrypted API keys |
| `internal/auth`, `audit` | sign-in, accounts, emergency access; audit log |
| `internal/titles` | title model: movies, series, seasons, episodes and their lifetimes |
| `internal/tasks` | stored tasks and schedules, recovery after a restart |
| `internal/connectors/…`, `httpx` | clients for Jellyfin, TMDB, SABnzbd and Prowlarr |
| `internal/releases` | what the name of a release says, and whether it is worth loading |
| `internal/acquisition` | searches, limits of indexers, scheduled check, hand-over to SABnzbd, its queue; `fakes` for tests |
| `internal/fileops` | the only way to change something outside, media files included: permission, preview mode, deletion by programs, journal and recovery |
| `internal/sorting` | finished downloads: complete or not, title, target, collisions, automation, comparison |
| `internal/chain` | how far a title, season or episode is, derived from searches, downloads, sorting and inventory; every page and program asks here |
| `internal/agent` | what programs can do, each operation once with its permission |
| `internal/api` | HTTP interface and MCP server on the internal port |
| `internal/foundry`, `ai` | Azure sign-in and deployments; one connection to a language model for all features |
| `internal/importers`, `importers/…` | reading histories from Netflix, Trakt and any table; interface for further sources |
| `internal/identify` | comparing names of titles |
| `internal/history` | imports, matching, review, watched state of media servers |
| `internal/wishes` | wishes and decisions |
| `internal/source`, `media`, `tmdbcache` | inventory snapshots, shared types, cache for lists |
| `internal/library` | inventory, gaps and wanted titles as the interface sees them |
| `internal/disk` | the only way to media folders, for reading |
| `internal/naming` | what a file name says: title, episode, cut, part, extra |
| `internal/probe` | running `ffprobe` with limits |
| `internal/quality` | comparing versions with the profile |
| `internal/clearing` | deleting whole titles, what belongs to them, and which ones might go |
| `internal/usage` | size of the libraries: daily measurement, sums, increase, estimate, import from enhancer |
| `internal/inventory` | media folders, scan, titles of files, versions, who may see what |
| `internal/gaps` | comparison of the inventory with the title model |
| `internal/planning` | watchlists, calendar, providers, Discover, personal suggestions, cancellation check |
| `internal/finder` | the search at the top: what of it somebody may know, how well it fits, how far it is |
| `internal/planning/suggest` | suggestions for everyone |
| `internal/scheduler`, `refresher`, `activity` | background work and its progress |
| `internal/maintenance`, `reset` | exclusive resets with recovery |
| `internal/server`, `web`, `i18n`, `logbuf` | HTTP, templates, translations, log view |

`.golangci.yml` enforces the boundaries: connectors know neither storage nor
interface, `domain` imports nothing, `server` and `web` reach storage and
connectors only through services, and only the packages that own application data
may write files.

### Requests and permissions

`internal/server/routes.go` lists every endpoint with the permission it needs
and the action written to the audit log. `guard` checks both before the handler
runs. A route without a permission is refused for everyone, and
`TestRightsMatrix` sends every route through the guard for every kind of account.

### Personal data

`internal/planning` takes the account from the acting person and never from a
request, so no page can ask for the list of somebody else. Keep it that way: no
user ID in routes or forms. `internal/history` works the same way. Titles from
personal lists and histories must not appear in logs, task errors or the audit log;
tasks for one person are registered as `Private`.

Never commit a real viewing history. `scripts/check-no-histories.sh` runs in CI and
refuses tables and files that look like one. Tests build theirs from invented titles.

### Media folders

`internal/disk` opens files in the media directory for reading, always through `os.Root`,
and has no function that writes. A test and the linter keep it that way, and the smoke
test compares the media before and after a scan and in preview mode. Pages get files from
`internal/inventory`, which filters by the acting person before it counts anything. Scans of
folders that are hidden from others are `Private` tasks, and log lines name folders by number.

### Changing files

Only `internal/fileops` changes media files; the linter refuses it elsewhere. A change is
a plan of steps (move, delete, remove an empty directory) that somebody was shown and
confirmed. `steps.go` stores each phase before the drive is touched and decides from what
the drive shows, never from what should have happened: an error does not say whether a
network drive did something. `drive_unix.go` holds the system calls, and none of them can
overwrite. Nothing leaves the library without another version that stays, except by a plan of the kind `titles`: only a
person can make one, `internal/clearing` derives it, and it is derived once more before it is confirmed and before its
first file goes. If you change anything there, run the test that interrupts every access:

```bash
MM_TEST_EVERY=1 go test -timeout 30m ./internal/fileops   # several minutes; without the variable every twentieth
```

`MM_TEST_DRIVE=<directory>` runs the tests on another drive, and `MM_TEST_SEED` repeats a
random sequence that failed. Never point either at a directory with real media.

### Downloads

The state of a download is stored before anything leaves the application, so a crash is
never followed by a blind repetition: `submitting` turns into `unclear`, and only what
SABnzbd says or a person decides leads out of it. Keep every call that changes something
in SABnzbd in `internal/fileops`; the linter refuses it elsewhere. An outage is
`tasks.Later`, which repeats without counting attempts.

To try it out, start `go run ./cmd/fakes -root <media directory>` and enter the printed
addresses and keys.

### Limits of indexers

Every search counts somewhere else, so `budget.claim` is the only way to ask an indexer: it
decides and books in one step. A question without an answer stays booked for some minutes,
because Prowlarr may count it later. Requests that count use `httpx.NewOnceClient`: Go repeats
a GET by itself when a connection it used before breaks. `TestTheSurveyNeverTouchesTheReserve`
plays weeks with another program, outages, lost answers and restarts, and
`TestTheRegularSearchNeverTouchesTheReserve` the same with the search for gaps beside it. Both run
one after the other in the same task and share its rules in `survey.go`.

### Search at the top

`finder.Own` answers from the database and only reads what the page of a title would show the same
person. `finder.Elsewhere` asks TMDB and leaves out what `Own` has shown. Whoever adds
something to it also adds it to `TestTheSearchGivesNothingAway`, which compares whole answers before
and after something hidden appears. `scripts/search-check.mjs` tries keyboard, phone and
width of the header in a browser; it is part of `make layout-check`.

### Hidden gaps

`library.Findings`, `CurrentRun` and `View` take out what is hidden, so nobody else has to know
about it. Whoever reads gaps from the database directly gets the hidden ones as well.

### Operations for programs

`internal/agent/operations.go` is the complete list. A new operation appears in both
interfaces; run `make openapi` afterwards. `TestRightsMatrix` in `internal/api` calls
every operation through both with each permission alone. Nothing there may change
settings, accounts, modules or tokens, and every list must come from a service that filters
by the acting person.

### Another source for histories

Implement `importers.Importer`: recognize the file and return its records as
title, day and, if the source knows them, series, season and episode, or the TMDB number.
Matching, review, preview and duplicates are independent of the source. Only add a format
that its service documents, or that its public source code shows as in `importers/trakt`. For
everything else there is `importers/table`, which asks what the columns mean.

### Tasks

Work that has to survive a restart goes through `internal/tasks`. A handler
declares what happens after a crash: `Repeat` for work that is safe to run twice,
`Review` to leave the decision to a person. Equal waiting tasks are merged by key.

### Migrations

Files in `internal/store/migrations` are named `NNNN_description.sql` and applied
once in order. Never change a published one. Tests upgrade from every earlier
version.

Running all of them takes longer than most tests. Tests that need an empty database copy one from
`internal/store/storetest`, which is migrated once for each package.

## Branches and releases

| Push to | Publishes |
| --- | --- |
| `develop` | `:dev`, `:sha-dev-…` |
| `main` | `:latest`, `:sha-…` |
| tag `X.Y.Z` on `main` | `:X.Y.Z`, `:X.Y` and a GitHub Release; `:latest` stays as it is |

`release.yml` runs all checks, builds a candidate, scans it with Trivy and tests
the running container. Packages of Alpine are always the current ones; gaps in them
that nobody has fixed yet do not block. The image for both platforms, with SBOM and signed
provenance, only gets its tags if its layers are the tested ones. A weekly run renews
`:latest`. `prune-images.yml` removes old commit images every week and keeps the newest 20 of
each branch.

Pull requests target `develop`. The maintainer merges `develop` into `main` and
tags with `make release BUMP=patch|minor|major`.
