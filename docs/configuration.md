# Configuration

## Environment variables

Only the sign-in and Azure are configured outside the interface.

| Variable | Default in the image | Description |
| --- | --- | --- |
| `MM_ACCESS_TEAM_DOMAIN` | – | Cloudflare Access team domain. **Required.** |
| `MM_ACCESS_AUD` | – | AUD tag of the Access application. **Required.** |
| `MM_ADMIN_EMAIL` | – | Administrator, restored at every start. Required until an administrator exists. |
| `MM_ALLOWED_HOSTS` | – | Further host names for the direct port, separated by commas. IP addresses, `localhost` and `mediamanager` are always accepted. Not needed for the public hostname. |
| `AZURE_RESOURCE_ID` | – | Full resource ID of an Azure AI Foundry or Azure OpenAI resource, see [AI](#ai). |
| `AZURE_TENANT_ID` | – | Tenant of the app registration. |
| `AZURE_CLIENT_ID` | – | Client ID of the app registration. |
| `AZURE_CLIENT_SECRET` | – | Client secret of the app registration. |
| `MM_UID`, `MM_GID` | owner of `/data`, else `65532` | User and group the container runs as, see [files](files.md#mount-the-media). Not `0`. |
| `TZ` | `Europe/Berlin` | Time zone for timestamps and nightly jobs. |
| `MM_ADDR` | `:8080` | Listen address. |
| `MM_API_ADDR` | `:8081` | Listen address for [programs](programs.md). Needs another port than `MM_ADDR`. Never publish it. |
| `MM_API_MAX_BYTES` | `4194304` | Longest answer for programs in bytes, from 16384 to 67108864. |
| `MM_DATA_DIR` | `/appdata` | Data directory. |
| `MM_MEDIA_DIR` | `/data` | Directory that contains the media folders. |
| `MM_AUTH_MODE` | `access` | `dev` signs in a test account; it only starts on `127.0.0.1`, see [development](development.md). |

## Settings

Everything else is set in the interface and saved automatically. Settings are
stored in the database. API keys are encrypted with AES-256-GCM and never shown
again; the key is created on first start as `master.key`.

### Media management

Add one or more Jellyfin servers with address and API key. MediaManager
reads from them, and asks them for a scan after [sorting](sorting.md#automation) if that
is on. The API key must belong to an administrator for that. Choose the libraries to compare and an interval for each
server; `0` means manual scans only. Changing the address requires the API key
again, so that a stored key never reaches another server.

If a server is unreachable, the last inventory stays and is marked as outdated.

### Media folders and quality

See [files and quality](files.md). Only administrators choose folders.

### Downloads and safety

SABnzbd, Prowlarr, category and reserve are described under [downloads](downloads.md), as
are the preview mode and whether programs may delete.

### Sorting

Automation, threshold, patterns, folder notes and what happens after sorting are
described under [sorting](sorting.md#automation).

### Metadata

- **TMDB:** API key or read access token, requests per second (5 by default),
  episode ratings (one more request per season on the first scan) and how
  metadata is renewed.

### AI

Optional and off by default. It is set up once for everything that uses a language
model: the personal [suggestions](planning.md#suggestions) and the opinion on
[versions](files.md#quality-profile) and unclear [downloads](sorting.md#automation). Everything else works without it. Suggestions
send titles and genres, only for people who agreed; the opinion on versions sends
technical data without titles. The agreement is for one address or Azure resource. After
any change of it everybody is asked again, even if the former one comes back.

**Azure AI Foundry:** set all four `AZURE_…` variables, restart the container and turn
on AI under **Administration > Settings > AI**. MediaManager signs in as the
app registration and finds the deployed text models in all AI resources of the
resource group. The app registration needs two roles:

| Role | Scope | For |
| --- | --- | --- |
| *Reader* | the resource group | finding resources and deployments |
| *Cognitive Services OpenAI User* | every resource whose models are used, or the resource group | using them |

If a role is missing, the settings page says which one. With *Reader* on the one
resource only, just that resource is used. The secret stays in the environment and
is never stored. Deployments are recognized by what Azure says they can do, not by
a list of names, so new models appear by themselves. *Automatic* prefers a current
model; you can choose one, and another one for suggestions.

**Another service:** without the variables, enter the address of any service with
the interface of OpenAI (such as `https://api.openai.com/v1` or a local one), a key
and a model.

### Interface

Default language, and language and region for TMDB. The region (`DE` by default)
decides which streaming providers and release dates are shown. Everyone can
choose their own interface language in the profile.

Installations from before the planning pages keep the region `US` and one request per
second. If the interface is German and the region does not fit, administrators
see a notice that changes both with one click.

### Other

Database size, exports, log level and resets. Exports never contain readable API
keys. A reset asks for confirmation and only runs while nothing else does:

| Reset | Deletes | Keeps |
| --- | --- | --- |
| Metadata | title details, cached lists, scan results | sources, media folders, files and their titles, wanted titles, personal data |
| Imported media | inventories, list of files and their titles, scan results, what the scheduled check has found | sources, media folders, wanted titles, personal data, title details, log of file changes |
| Factory | sources, media folders, API keys, settings, wanted titles, title details, searches, results, log of file changes, history of sizes, titles to keep | accounts with their watchlists, histories and wishes, modules, tokens for programs, audit log, `master.key` |

Files on your media servers and in your media folders are never touched.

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
opened are renewed when they are opened again. What people type into the search is not
stored. Scans
use what is stored and only request titles they do not know yet. Long lists are
loaded when somebody opens them.

If TMDB asks for fewer requests (`429`), all requests wait for the time it names.
One person can cause a burst of about 60 requests and then one per second, so
browsing cannot slow down everyone else. Nobody can tell from a title page whether
somebody else has opened or listed the title.

At night, metadata nobody has used for 30 days is deleted. Titles in the library,
under *Wanted*, on a watchlist, in a history or wished for stay.

## Background tasks

Scans, metadata updates and their schedules are stored in the database. After a
restart, interrupted tasks run again and planned ones keep their time.
**Administration > Activity** lists the latest tasks. Tasks caused by somebody's
watchlist, history or suggestions are neither listed nor logged.

A first scan loads details of every title and can take several minutes. The start
page shows how far it is and how long it will take. More requests per second make it
faster.

## How titles are matched

- The TMDB ID stored in Jellyfin is used if there is one. Otherwise title and
  year must match exactly one TMDB title; unclear cases are listed as unresolved.
- **Series:** only episodes that have aired count as missing. Specials count only
  if you turn them on.
- **Movies:** if a movie belongs to a TMDB collection, its released parts you do
  not own are listed.
- With several servers, an episode counts as present if any of them has it. Files in
  [media folders](files.md#media-server-and-folders) count as well.
- [Hidden gaps](planning.md#hide-gaps) do not count: a series counts as complete if nothing else
  is missing.
- Titles under *Wanted* are compared too, but never count as owned.
