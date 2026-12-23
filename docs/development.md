# Development

## Run it locally

You need the Go version from [`go.mod`](../go.mod). Generated templates and CSS
are committed, so nothing else has to be installed to build.

```bash
make seed SEED_OUT=./appdata   # invented library, accounts and watchlists, no server needed
make run                       # http://127.0.0.1:8080
```

`make run` uses `MM_AUTH_MODE=dev`: every request is signed in as a test account
and the server refuses to listen on anything but a loopback address. To see the
interface as someone else:

```bash
MM_DEV_USER=user@example.com MM_DEV_ROLE=User make run       # role User
MM_DEV_USER=waiting@example.com MM_DEV_ROLE=none make run    # waiting account
go run ./cmd/mediamanager                                    # setup page
```

## Change the interface

```bash
make tools      # once: downloads the Tailwind binary to ./bin
make generate   # after editing *.templ
make css        # after using new Tailwind classes
```

Commit the generated files; CI compares them. Texts live in
`internal/i18n/locales/en.json` and `de.json`, and every key belongs in both. The
content security policy forbids inline scripts and styles.

## Check a change

```bash
make vet
make test                       # Go tests, browser script tests, release guards
golangci-lint run ./...         # style and package boundaries
docker build -t mediamanager-smoke:local .
bash scripts/container-smoke.sh
```

## Packages

| Package | Purpose |
| --- | --- |
| `cmd/mediamanager` | server, `healthcheck`, `user` commands |
| `cmd/container-init` | prepares `/appdata`, gives up root, starts the server |
| `cmd/seed` | invented data for development |
| `internal/domain` | users, roles, permissions, actors; no dependencies |
| `internal/store` | SQLite, numbered migrations |
| `internal/config`, `crypto` | settings and encrypted API keys |
| `internal/auth`, `audit` | sign-in, accounts, emergency access; audit log |
| `internal/titles` | title model: movies, series, seasons, episodes and their lifetimes |
| `internal/tasks` | stored tasks and schedules, recovery after a restart |
| `internal/connectors/jellyfin`, `connectors/tmdb`, `ai`, `httpx` | clients for other services |
| `internal/source`, `media`, `tmdbcache` | inventory snapshots, shared types, cache for lists |
| `internal/library` | inventory, gaps and virtual collection as the interface sees them |
| `internal/gaps` | comparison of the inventory with the title model |
| `internal/planning` | watchlists, calendar, providers, Discover |
| `internal/planning/suggest` | suggestions |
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
user ID in routes or forms. Titles from personal lists must not appear in logs,
task errors or the audit log.

### Tasks

Work that has to survive a restart goes through `internal/tasks`. A handler
declares what happens after a crash: `Repeat` for work that is safe to run twice,
`Review` to leave the decision to a person. Equal waiting tasks are merged by key.

### Migrations

Files in `internal/store/migrations` are named `NNNN_description.sql` and applied
once in order. Never change a published one. Tests upgrade from every earlier
version.

## Branches and releases

| Push to | Publishes |
| --- | --- |
| `develop` | `:dev`, `:sha-dev-…` |
| `main` | `:latest`, `:sha-…` |
| tag `X.Y.Z` on `main` | `:X.Y.Z`, `:X.Y` and a GitHub Release; `:latest` stays as it is |

`release.yml` runs all checks, builds a candidate, scans it with Trivy and tests
the running container. Only then is the image pushed for both platforms, with SBOM
and signed provenance. `prune-images.yml` removes old commit images every week.

Pull requests target `develop`. The maintainer merges `develop` into `main` and
tags with `make release BUMP=patch|minor|major`.
