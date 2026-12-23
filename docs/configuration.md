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

- **TMDB:** API key or read access token, requests per second, episode ratings
  (one more request per season on the first scan) and the local cache, which is
  refreshed in small steps and cleaned up at night.
- **AI suggestions:** optional. Enter the full chat completions URL of an
  OpenAI- or Azure-compatible endpoint, a key and a model. Titles from your
  library are sent to that endpoint. Off by default.

### Interface

Default language, and language and region for TMDB. Everyone can choose their
own interface language in the profile.

### Other

Database size, exports, log level and resets. Exports never contain readable API
keys. A reset asks for confirmation and only runs while nothing else does:

| Reset | Deletes | Keeps |
| --- | --- | --- |
| Metadata | TMDB cache, scan results | sources, virtual collection |
| Imported media | inventories, scan results | sources, virtual collection, TMDB cache |
| Factory | sources, API keys, settings, virtual collection, results | accounts, roles, audit log, `master.key` |

Files on your media servers are never touched.

## How titles are matched

- The TMDB ID stored in Jellyfin is used if there is one. Otherwise title and
  year must match exactly one TMDB title; unclear cases are listed as unresolved.
- **Series:** only episodes that have aired count as missing. Specials count only
  if you turn them on.
- **Movies:** if a movie belongs to a TMDB collection, its released parts you do
  not own are listed.
- With several servers, an episode counts as present if any of them has it.
- Titles in the virtual collection are compared too, but never count as owned.
