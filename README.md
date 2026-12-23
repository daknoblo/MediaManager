# MediaManager

[![CI](https://github.com/daknoblo/MediaManager/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/daknoblo/MediaManager/actions/workflows/ci.yml)
[![CodeQL](https://github.com/daknoblo/MediaManager/actions/workflows/codeql.yml/badge.svg?branch=main)](https://github.com/daknoblo/MediaManager/actions/workflows/codeql.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

MediaManager shows what is missing from your media library. It reads your
[Jellyfin](https://jellyfin.org/) servers, compares them with
[TMDB](https://www.themoviedb.org/) and lists missing seasons, episodes and
movies of a collection. It never changes your media.

> [!NOTE]
> This is a personal side project built with heavy AI assistance.

## What it does

- **Gaps:** missing seasons and episodes that have aired, and missing entries of
  movie collections, per library or across several Jellyfin servers.
- **Suggestions:** trending titles, recommendations based on your library and
  upcoming releases, optionally with picks from an AI model.
- **Statistics:** completeness, ratings, genres, growth, announced and recent
  releases.
- **Virtual collection:** keep an eye on titles you do not own. Works with TMDB
  alone, without a media server.
- **Accounts and roles:** people sign in through Cloudflare Access. Roles decide
  who may see the library, start scans or change settings. Changes are written
  to an audit log.
- English and German interface, usable on phones.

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
| [Installation](docs/installation.md) | Compose, Cloudflare Access, first steps, update, backup |
| [Accounts and roles](docs/accounts.md) | Approval, permissions, emergency access, audit log |
| [Configuration](docs/configuration.md) | Environment variables, settings, how titles are matched |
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

[MIT License](LICENSE)
