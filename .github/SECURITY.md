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
- Uploaded histories are limited in size and lines, also once they are unpacked, read in
  memory and not kept. MediaManager never signs in to a streaming service.
- A language model gets titles and genres only for people who agreed, technical data of
  files without names if that is turned on, and names of unclear downloads if that is
  turned on. Its answers never delete anything.
- Media files are only moved and deleted by one package that checks permission, preview
  mode and whether programs may delete, right before each file. After installing and
  updating it changes nothing until an administrator allows it.
- Folders are opened below the media directory, symbolic links are not followed, and
  `ffprobe` runs without root and without network protocols, with limits
  for time and output.
- Files of folders that only administrators may see are left out of every list, number,
  search and title page on the server. Logs do not name them.
- How far something is on its way is worked out for each person from what that person may
  see. Nobody learns who wished for something without the permission to decide about
  wishes, and people who only wish get no names of releases, programs or folders.
- Programs use a port of their own that is not published, and only with a token. Tokens
  are stored as SHA-256 hashes, act with the permissions their role and their owner share,
  and end with the account. Settings, accounts and folders for administrators are out of
  reach for them.
- Whatever changes something in SABnzbd passes one place that checks permission, preview
  mode and whether programs may delete.
- The scheduled check only asks indexers and writes a list without links. It leaves out folders
  that only administrators may see, and nothing it finds can be loaded without a search and a
  confirmation.
- NZB files are fetched by MediaManager. A redirect may lead to the indexer that is
  entered in Prowlarr or to a public address, never into the own network. Links and keys
  do not appear in logs, errors, pages, answers or the audit log.
- API keys are encrypted at rest and removed from logs. They are only sent to
  the address they were entered for.

## Known limits

These are deliberate and need no report:

- Whoever can use Docker or read `appdata` on the server controls the
  installation. `master.key` lies next to the database it protects, and the
  emergency commands need no password.
- MediaManager connects to the Jellyfin, SABnzbd, Prowlarr and AI addresses that people
  with the settings permission enter, including private ones.
- Whoever may view the library sees names and categories of jobs other programs
  gave to SABnzbd, except those that end up in hidden folders.
- If somebody asks for a release that an administrator is loading for a hidden folder at
  the same moment, the second request waits for the first. The wait is not explained, but
  an unusually long one can be noticed.
- If an administrator has loaded a release for a hidden folder and SABnzbd did not say
  where it ended, a later download of the same release by somebody else only appears for
  sorting once it is complete, and an older one disappears from sorting after a reset of
  the media data.
- If SABnzbd sees the media under other paths than MediaManager, hidden folders are only
  recognized by their name. Use the same path in both.
- Whoever takes over a history with TMDB numbers can notice for a moment which of these titles
  MediaManager knew before, because the details of the others are only fetched then. Why it
  knew them stays open.
- Names of releases come from strangers and reach the language models that use the tools.
- Log output can contain server addresses. It is visible with the settings
  permission.
- `MM_AUTH_MODE=dev` signs everyone on the machine in. It only starts on a
  loopback address and never in the image.
