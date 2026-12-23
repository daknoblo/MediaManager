# Configuration

## Environment variables

Only the sign-in is configured outside the interface.

| Variable | Default in the image | Description |
| --- | --- | --- |
| `MM_ACCESS_TEAM_DOMAIN` | – | Cloudflare Access team domain. **Required.** |
| `MM_ACCESS_AUD` | – | AUD tag of the Access application. **Required.** |
| `MM_ADMIN_EMAIL` | – | Administrator, restored at every start. Required until an administrator exists. |
| `MM_ALLOWED_HOSTS` | – | Further host names for the direct port, separated by commas. IP addresses, `localhost` and `mediamanager` are always accepted. Not needed for the public hostname. |
| `TZ` | `Europe/Berlin` | Time zone for timestamps and nightly jobs. |
| `MM_ADDR` | `:8080` | Listen address. |
| `MM_DATA_DIR` | `/appdata` | Data directory. |
| `MM_AUTH_MODE` | `access` | `dev` signs in a test account; it only starts on `127.0.0.1`, see [development](development.md). |

## Settings

Everything else is set in the interface and saved automatically. Settings are
stored in the database. API keys are encrypted with AES-256-GCM and never shown
again; the key is created on first start as `master.key`.

### Media management

Add one or more Jellyfin servers with address and API key. MediaManager only
reads from them. Choose the libraries to compare and an interval for each
server; `0` means manual scans only. Changing the address requires the API key
again, so that a stored key never reaches another server.

If a server is unreachable, the last inventory stays and is marked as outdated.

### Metadata

- **TMDB:** API key or read access token, requests per second (5 by default),
  episode ratings (one more request per season on the first scan) and how
  metadata is renewed.
- **AI suggestions:** optional. Enter the full chat completions URL of an
  OpenAI- or Azure-compatible endpoint, a key and a model. Titles from your
  library are sent to that endpoint. Off by default.

### Interface

Default language, and language and region for TMDB. The region (`DE` by default)
decides which streaming providers and release dates are shown. Everyone can
choose their own interface language in the profile.

### Other

Database size, exports, log level and resets. Exports never contain readable API
keys. A reset asks for confirmation and only runs while nothing else does:

| Reset | Deletes | Keeps |
| --- | --- | --- |
| Metadata | title details, cached lists, scan results | sources, virtual collection, watchlists |
| Imported media | inventories, scan results | sources, virtual collection, watchlists, title details |
| Factory | sources, API keys, settings, virtual collection, title details, results | accounts with their watchlists, roles, audit log, `master.key` |

Files on your media servers are never touched.

## How metadata stays current

Titles, seasons and episodes are stored locally and requested from TMDB again when
they are outdated:

| Data | Lifetime |
| --- | --- |
| Running series, their newest season, unreleased and recent movies | 1 day |
| Other titles, including their offers, and movie collections | 7 days |
| Finished seasons | 30 days |
| Lists in Discover | 1 day |
| List of streaming providers | 7 days |

Every 15 minutes, a task renews outdated entries, at most 1 % of all and never more
than 500 per run. Interval and percentage can be changed. Titles somebody only
opened are renewed when they are opened again. Search terms are not stored. Scans
use what is stored and only request titles they do not know yet. Long lists are
loaded when somebody opens them.

If TMDB asks for fewer requests (`429`), all requests wait for the time it names.
One person can cause a burst of about 60 requests and then one per second, so
browsing cannot slow down everyone else. Nobody can tell from a title page whether
somebody else has opened or listed the title.

At night, metadata nobody has used for 30 days is deleted. Titles in the library,
in the virtual collection or on a watchlist stay.

## Background tasks

Scans, metadata updates and their schedules are stored in the database. After a
restart, interrupted tasks run again and planned ones keep their time.
**Administration > Activity** lists the latest tasks. Tasks caused by somebody's
watchlist are neither listed nor logged.

## How titles are matched

- The TMDB ID stored in Jellyfin is used if there is one. Otherwise title and
  year must match exactly one TMDB title; unclear cases are listed as unresolved.
- **Series:** only episodes that have aired count as missing. Specials count only
  if you turn them on.
- **Movies:** if a movie belongs to a TMDB collection, its released parts you do
  not own are listed.
- With several servers, an episode counts as present if any of them has it.
- Titles in the virtual collection are compared too, but never count as owned.
