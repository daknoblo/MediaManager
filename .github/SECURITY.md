# Security policy

## Supported versions

Only the newest image of `:latest` receives fixes. `:dev` is for testing.

## Reporting a vulnerability

Please do not open a public issue. Use private vulnerability reporting:

**[Report a vulnerability](https://github.com/daknoblo/MediaManager/security/advisories/new)**

Helpful details are the version from the **About** page, how it is deployed, what
an attacker needs and gains, and steps to reproduce on a fresh instance. Remove
API keys, tokens and server addresses. This is a side project, so a first reply
may take a couple of weeks.

## How access is protected

- Every request needs a Cloudflare Access token with valid signature, issuer,
  audience and lifetime. The plain email header and service tokens are refused.
- Every route declares a permission and is refused without it.
- Requests from other sites cannot change anything, and requests without a token
  must use a known host name.
- Lists, histories and wishes are read for the signed-in account only; no route
  takes the ID of another one. Logs, the audit log and errors name no titles from them.
- Uploaded histories are limited in size and lines, read in memory and not kept.
- A language model gets titles and genres only for people who agreed, and technical data
  of files without names if that is turned on.
- Media are only read. Folders are opened below the media directory, symbolic links are
  not followed, and `ffprobe` runs without root and without network protocols, with limits
  for time and output.
- Files of folders that only administrators may see are left out of every list, number,
  search and title page on the server. Logs do not name them.
- API keys are encrypted at rest and removed from logs. They are only sent to
  the address they were entered for.

## Known limits

These are deliberate and need no report:

- Whoever can use Docker or read `appdata` on the server controls the
  installation. `master.key` lies next to the database it protects, and the
  emergency commands need no password.
- MediaManager connects to the Jellyfin and AI addresses that people with the
  settings permission enter, including private ones.
- Log output can contain server addresses. It is visible with the settings
  permission.
- `MM_AUTH_MODE=dev` signs everyone on the machine in. It only starts on a
  loopback address and never in the image.
