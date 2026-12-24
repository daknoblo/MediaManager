# Accounts and roles

## Signing in

People sign in through Cloudflare Access. MediaManager verifies the signed token
that Access adds to every request (signature, team, application, validity) and
takes the email address from it. There are no passwords, and the plain email
header is ignored. Access service tokens are refused.

- The account in `MM_ADMIN_EMAIL` becomes administrator at every start.
- Anyone else who passes your Access policy for the first time gets an account
  that is **waiting**. It can do nothing until someone assigns a role under
  **Administration > Users**. The menu shows how many accounts are waiting.
- You can also create accounts there before the first sign-in.
- A disabled account stays locked even if Access lets the person through. A
  deleted account starts over as waiting.

## Roles

Every account has one role. Three roles are built in: **Admin** has every
permission and cannot be changed. **User** has none of the permissions below by
default, but you can add some. **Agent** is meant for [programs](programs.md): it can
view the library, scan, sort, load and wish, but not delete. Create further roles as needed; a role can be
deleted once no account uses it.

Every role includes [planning](planning.md): watchlist, calendar, providers,
Discover, suggestions, history, cancellation check and title pages. It also includes the list of owned titles,
viewing the virtual collection, and the own profile. These pages tell whether a
title is in the library, but not on which server or in which library it is, or
what is missing.

| Permission | Allows |
| --- | --- |
| View the library | files and versions, servers and libraries of a title, gaps, statistics, activity |
| Sort | start scans and background jobs, assign unclear files, [sort downloads](sorting.md), ask the AI about versions; includes viewing the library |
| Load | [search for releases, load them and control SABnzbd](downloads.md); add and remove titles of the virtual collection; includes viewing the library |
| Delete | [delete versions](sorting.md#delete-versions), replace files when sorting, delete downloads with their files (needs *Load* as well) |
| Settings | settings, quality profile, connections, exports, log output, audit log, reset |
| Manage users and roles | accounts and roles |
| Wish for titles | [wish](planning.md#wishes) for movies, series and seasons |
| Approve or reject wishes | see the wishes of everybody and decide about them |

Only administrators choose [media folders](files.md#choose-folders) and see folders that
are marked as visible to administrators only. No permission replaces that.

Rules the server enforces:

- At least one active administrator always remains.
- Account managers can only grant, change or remove permissions their own role
  has. Only administrators can manage administrators.

## Private and shared

| Private to each account | Shared |
| --- | --- |
| watchlist with status, history, ratings, suggestions, consent to AI, chosen providers, interface language | library, gaps, virtual collection, title details |

Wishes are visible to the person and to everyone who may decide about them.

Administrators cannot open the lists and histories of others, and neither logs nor
the audit log name titles from them. The audit log only records that somebody
changed the own list or imported a history. Deleting an account deletes all of it;
resets do not. Like all data, it is stored unencrypted in the database, so whoever can read `appdata` on
the server can read it.

### Jellyfin accounts

Administrators can link an account with an account on a Jellyfin server under
**Administration > Users**. What was watched with it then appears in the history of
that person, so choose the right one. The person can switch this off. The page names
the account, never what was watched.

## Emergency access

Use this when Cloudflare Access is down or misconfigured, or when nobody is
administrator any more. You need a shell on the server.

```bash
docker exec mediamanager /app/mediamanager user list
docker exec mediamanager /app/mediamanager user set-role you@example.com admin
docker exec mediamanager /app/mediamanager user login-link you@example.com
```

`login-link` prints a link for the direct port. It works once and for ten
minutes, and opens a session of eight hours. From another computer, forward the
port first and then open the link:

```bash
ssh -L 8103:127.0.0.1:8103 your-server
```

Use a private browser window: browsers send cookies to every port of an address,
so other services on `127.0.0.1` would see the session cookie. It only works from
the network address that opened the link.

Links and their sessions do not work through Cloudflare. `set-role` also creates
an account and enables a disabled one; the role `none` sets it back to waiting.

## Audit log

**Administration > Audit log** shows who changed what: accounts, roles, settings,
sources, scans, downloads, changes of files, tokens, exports, resets, sign-in links, and refused attempts.
Actions of programs start with `agent.` and carry the name of the token; what only would
have happened is marked as a preview. Names of files are not in the log but under
**Downloads > Changes**. The log contains no API keys, tokens or names of
releases.

Within ten minutes, repeating the same action, such as starting a scan, is listed
once. Of different refusals of one kind, the first five are listed, followed by a
note. The newest 50,000 entries are kept, also after a reset. Programs have 50,000 of their
own, so they cannot push out what people did. A program that repeats the same action
more than 20 times in ten minutes is noted once more and then not again for a while.
