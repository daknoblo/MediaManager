# Installation

## Requirements

- Docker with Compose.
- A domain on Cloudflare and a [Cloudflare Tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/)
  to the server.
- A [TMDB](https://www.themoviedb.org/settings/api) API key or read access token.
- Optional: one or more Jellyfin servers with an API key.

## 1. Protect the hostname with Cloudflare Access

In the [Cloudflare dashboard](https://dash.cloudflare.com/):

1. Open **Zero Trust > Access controls > Applications** and create a
   **Self-hosted** application with the public hostname you want to use, for
   example `media.example.com`. Leave the path empty.
2. Add an **Allow** policy for the people who may sign in. Do not add a *Bypass*
   policy: requests that skip Access carry no token and are refused.
3. Collect the values for the next step:

| Variable | Where to find it |
| --- | --- |
| `MM_ACCESS_TEAM_DOMAIN` | **Zero Trust > Settings**, team domain, such as `yourteam.cloudflareaccess.com` |
| `MM_ACCESS_AUD` | the application under **Access controls > Applications**, **Edit**, **Additional settings**, *Application Audience (AUD) Tag* |
| `MM_ADMIN_EMAIL` | your address as you use it to sign in to Access |

None of these values is a secret, but they are specific to your installation.

## 2. Start the container

Create a directory, save
[`docker-compose.example.yml`](../deploy/docker-compose.example.yml) in it as
`docker-compose.yml` and replace the three placeholders. The example joins the
existing Docker network `docker_global`; change the name if yours differs.

```bash
docker compose up -d
docker compose logs -f
```

The container creates and protects `./appdata` itself; no `chown` is needed. It
starts as root for that step only and then runs as an ordinary user.

Open `http://127.0.0.1:8103` on the server to check the configuration. If a
value is missing, the setup page names it. Otherwise you see *Sign-in required*,
which is correct on the direct port.

## 3. Connect the tunnel

Add the public hostname to your tunnel with one of these services:

- `http://mediamanager:8080` if `cloudflared` runs in the same Docker network.
  The `ports` entry is then only needed for
  [emergency access](accounts.md#emergency-access).
- `http://127.0.0.1:8103` if `cloudflared` runs directly on the server.

The hostname must be the one from step 1. Open it, sign in, and you are the
administrator.

Keep the port on `127.0.0.1`. MediaManager checks the signature of every
request, so other machines could not sign in, but there is no reason to offer
the port to them.

## 4. First steps

1. **Administration > Settings > Metadata:** open TMDB and enter the key. Under
   **Interface**, check language and region: offers of streaming providers and
   release dates apply to the region.
2. **Media management:** add your Jellyfin server and select its
   libraries. Without a media server, add titles under **Incoming > Wanted**.
3. Optional: mount your media, read-only at first, and choose [media folders](files.md).
4. Start a scan under **Incoming > Gaps**.
5. Optional: connect SABnzbd and Prowlarr for [downloads](downloads.md).
6. Optional: let finished downloads be [sorted](sorting.md). Until an administrator
   switches the preview mode off, you only see what would happen.
7. Optional: set up [AI](configuration.md#ai) for suggestions.
8. **Administration > Users:** approve everyone else, see [accounts](accounts.md).

### Coming from other tools

| From | What you can take over |
| --- | --- |
| [AutoFileMover](https://github.com/daknoblo/AutoFileMover) | folder notes, patterns, threshold and AI hint from a copy of its database, see [sorting](sorting.md#take-over-from-autofilemover). Let it run beside the preview first |
| enhancer | the history of sizes and confirmed savings from a copy of its database, see [files](files.md#take-over-the-history-from-enhancer) |
| [waim](https://github.com/daknoblo/waim) or another MediaManager | the list of wanted titles, called *virtual collection* in waim: save *Export sync state* there under **Settings > Other** and choose the file under **Incoming > Wanted**. Titles are only added |
| Netflix, Trakt, Prime Video, Disney+ and others | what each person has watched, see [history](planning.md#history) |

Everything else, such as the list of files, scan results and gaps, is found again by the
first scans.

## Update

```bash
docker compose pull
docker compose up -d
```

If an update changes the database, MediaManager first saves a copy in
`appdata/backup/` and keeps the last five. The preview mode, stored comparisons and
everything else stay as they are.

### Go back to the image from before

An older image refuses to open a newer database and says so in its log. The copy from
before the update still fits:

1. Stop the container: `docker compose stop`.
2. Find the copy: `ls -t appdata/backup`. Its name contains the version of the
   database and the time, for example `mediamanager-v26-20260131T120000.123456789.db`.
3. Put it in place and remove what belongs to the newer database:

   ```bash
   cp appdata/backup/<name of the copy> appdata/mediamanager.db
   rm -f appdata/mediamanager.db-wal appdata/mediamanager.db-shm
   ```

4. Enter the older image in the Compose file, for example by its digest or its
   `sha-…` tag, and run `docker compose up -d`.

What happened after the update is missing then: wishes, decisions, hidden gaps, remembered search
terms, measured sizes, comparisons, settings
and what was found by searches. Files stay where they are. Loads that were handed over since then are known to
SABnzbd, but no longer to MediaManager. You can update again at any time.

From the first version that can [sort](sorting.md) on, the preview mode is on after an
update, whatever was chosen before. Files are only moved or deleted once an administrator
switches it off. Loading continues as before. Before you go back to an older image, wait
until nothing is listed as waiting under **Library > File changes**: it does not know about a
file that is being moved.

`MM_DATA_DIR` and `/data` must not contain each other. If you changed `MM_DATA_DIR` to
`/data`, set `MM_MEDIA_DIR` to another directory.

People who agreed to an AI service with an image from before the downloads are asked once
more. Images from before the media folders always ran as user 65532. The current one hands
`appdata` to the owner of your media if they are mounted, and an older image takes it
back by itself.

To try `:dev`, use a separate directory, container name and port. Do not point
two containers at the same `appdata`.

## Backup

Stop the container and copy `appdata`:

| File | Content |
| --- | --- |
| `mediamanager.db` | settings, accounts, audit log, list of files, scan results |
| `master.key` | key for the stored API keys |
| `backup/` | database copies made before updates |

Treat the copy as a secret: together, both files reveal the stored API keys.
Without `master.key` the API keys have to be entered again.

## Problems

| Page | Meaning |
| --- | --- |
| *Set up MediaManager* | a variable is missing or has an unusable value |
| *Sign-in required* | the request did not come through Cloudflare Access |
| *Sign-in not confirmed* | the token is expired, or team domain or AUD do not match; the log names the reason |
| *Waiting for approval* | an administrator has to approve the account |
| *Unexpected host name* | the direct port was opened under an unknown name, see `MM_ALLOWED_HOSTS` |
