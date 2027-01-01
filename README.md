# MediaManager

[![CI](https://github.com/daknoblo/MediaManager/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/daknoblo/MediaManager/actions/workflows/ci.yml)
[![CodeQL](https://github.com/daknoblo/MediaManager/actions/workflows/codeql.yml/badge.svg?branch=main)](https://github.com/daknoblo/MediaManager/actions/workflows/codeql.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

MediaManager shows what is missing from your media library, what is there twice, and
helps you plan what to watch. It reads your [Jellyfin](https://jellyfin.org/) servers, compares
them with [TMDB](https://www.themoviedb.org/) and lists missing seasons, episodes
and movies of a collection. Everyone gets a private watchlist, a calendar and an
overview of what the streaming services offer. It sorts finished
downloads into the library. After installing it only shows what it would change; an
administrator decides when that is more than a preview.

> [!NOTE]
> This is a personal side project built with heavy AI assistance.

![The start page with the next releases, what is being watched and suggestions](docs/images/start.webp)

## What it does

- **Gaps:** missing seasons and episodes that have aired, and missing entries of
  movie collections, per library or across several Jellyfin servers. What nobody wants can be hidden.
- **Files and quality:** reads media folders and shows resolution, codec, HDR, audio
  and subtitles. Finds titles that exist in several versions and suggests which one
  could stay and how much space that saves.
- **Cleaning up:** lists titles you can perhaps do without, each with its reason, and deletes whole titles
  or seasons once you have seen and confirmed every single file.
- **Watchlist and calendar:** every person marks titles as planned, watching,
  watched or dropped. The calendar shows coming episodes and movies for that list
  and for the library. Nobody sees the list or history of anybody else.
- **Streaming providers:** choose the services you pay for and those you want to
  browse. *Discover* lists their whole offer with filters for type, genre, year
  and rating; title pages show who has a title. Subscription, rental and purchase
  are kept apart.
- **History:** import what you watched from files of Netflix, Trakt or any other service, or
  let Jellyfin add it. Unclear titles are settled in a short review.
- **Suggestions:** picked for each person from history, watchlist and ratings, with
  a reason for every title, and limited to the own subscriptions if wanted.
  Optionally with picks from an AI model, for those who agree.
- **Cancellation check:** what only one of your subscriptions has, what others have
  too, and what you already own.
- **One chain from gap to library:** missing or wished for, search, choice, loading,
  sorting, available. Every page shows the same state, the next step and, if it is stuck,
  the reason. The start page collects what waits for you.
- **One search for everything:** at the top of every page, with typing errors, original titles,
  years and episodes. It says at once what is there, on its way, incomplete or wished for, and
  what to do next.
- **Storage statistics:** size of each library and its history, increase per month, largest titles,
  and what the files consist of. Gaps instead of wrong numbers if a drive was missing.
- **Search and downloads:** finds releases through Prowlarr for gaps, wishes and titles
  that could be smaller or better, explains which ones fit your quality profile, and hands
  the one you confirm over to SABnzbd. The words it searches for can be changed and kept for a
  title. Shows and controls its queue.
- **Regular search for gaps:** looks for some of the gaps every day, new episodes first and
  within the limits of your indexers, and presents what fits. You choose and confirm.
- **Scheduled check:** if you turn it on, looks at a few titles a day whether something smaller
  or better exists, within the limits of your indexers, and makes a list with the possible
  saving. It never loads anything by itself.
- **Sorting:** recognizes finished downloads, shows where they belong and what the library
  has already, and moves them there. Unclear ones wait for a decision,
  and you name what TMDB does not know. Runs beside another
  program first and compares the results. Every change can be continued after an
  interruption, and nothing is overwritten.
- **Wishes:** people ask for a movie, series or season; others approve and choose what
  to load. The person who asked sees how far it is.
- **Agents and scripts:** the same functions as MCP tools and HTTP interface on an
  internal port, with tokens, modules, a preview mode and an audit log.
- **Statistics:** completeness, ratings, genres, growth, announced and recent
  releases.
- **Wanted:** a list shared by all accounts with titles the library
  should get. They count as gaps until they are there. Works with TMDB alone,
  without a media server.
- **Accounts and modules:** people sign in through Cloudflare Access.
  Administrators may do everything and switch on for each user what else is open to them,
  such as wishes or downloads. Everyone else only sees whether a title is there. Changes are written to an audit log.
- English and German interface, usable on phones.

## A look at it

| | |
| --- | --- |
| ![A title with its versions](docs/images/title.webp)<br>A title and everything known about its files | ![Versions of a movie with a suggestion](docs/images/files.webp)<br>Which version could stay, and why |
| ![Downloads that wait for a decision](docs/images/intake.webp)<br>Finished downloads and where they belong | ![Trial run](docs/images/comparison.webp)<br>The trial run: the preview, compared with another program |
| ![Smaller and better releases](docs/images/improvements.webp)<br>What would be smaller or better | ![Space gained by month](docs/images/changes.webp)<br>Every change, and the space it brought |
| ![Queue of SABnzbd](docs/images/downloads.webp)<br>The queue of SABnzbd | ![Suggestions](docs/images/suggestions.webp)<br>Suggestions with their reasons |

<p>
<img src="docs/images/start-phone.webp" width="260" alt="Start page on a phone">
<img src="docs/images/intake-phone.webp" width="260" alt="Sorting on a phone">
</p>

All titles, people and files are invented. `make demo` shows the same on your computer
without any other service, see [development](docs/development.md#demo-and-pictures).

## Quick start

You need Docker, a Cloudflare account with a tunnel to the server, and a free
[TMDB API key](https://www.themoviedb.org/settings/api).

1. Create an Access application for the public hostname of MediaManager.
2. Copy [`deploy/docker-compose.example.yml`](deploy/docker-compose.example.yml)
   to `docker-compose.yml` and enter three values: team domain, AUD tag and your
   email address.
3. Run `docker compose up -d` and open the public hostname.

[Installation](docs/installation.md) describes every step. Until the values are
set, MediaManager shows only a setup page.

## Documentation

| Page | Content |
| --- | --- |
| [Installation](docs/installation.md) | Compose, Cloudflare Access, first steps, coming from other tools, update, way back, backup |
| [Files and quality](docs/files.md) | Media folders, recognition, versions, quality profile |
| [Downloads](docs/downloads.md) | SABnzbd, Prowlarr, target folder, search, limits, preview mode |
| [Sorting and deleting](docs/sorting.md) | Preview, switching over, automation, replacing, deleting versions and whole titles, cleaning up |
| [Access for programs](docs/programs.md) | Tokens, MCP, HTTP interface |
| [Planning](docs/planning.md) | Watchlist, history, suggestions, cancellation check, wishes, calendar, providers, Discover |
| [Accounts and modules](docs/accounts.md) | Approval, modules, emergency access, audit log |
| [Configuration](docs/configuration.md) | Environment variables, settings, AI, how titles are matched |
| [Development](docs/development.md) | Building, testing, package structure, releases |
| [Security policy](.github/SECURITY.md) | Reporting vulnerabilities, known limits |

## Image tags

| Tag | Content |
| --- | --- |
| `ghcr.io/daknoblo/mediamanager:latest` | stable, follows `main` |
| `ghcr.io/daknoblo/mediamanager:dev` | development, follows `develop` |

Images exist for `linux/amd64` and `linux/arm64`. They are scanned before they
are published and carry an SBOM and signed build provenance:

```bash
gh attestation verify oci://ghcr.io/daknoblo/mediamanager:latest --owner daknoblo
```

## Credits

This product uses the TMDB API but is not endorsed or certified by TMDB.
Availability at streaming providers comes from [JustWatch](https://www.justwatch.com/)
through TMDB.

[MIT License](LICENSE)
