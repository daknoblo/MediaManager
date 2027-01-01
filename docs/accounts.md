# Accounts and modules

## Signing in

People sign in through Cloudflare Access. MediaManager verifies the signed token
that Access adds to every request (signature, team, application, validity) and
takes the email address from it. There are no passwords, and the plain email
header is ignored. Access service tokens are refused.

- The account in `MM_ADMIN_EMAIL` becomes administrator at every start.
- Anyone else who passes your Access policy for the first time gets an account
  that is **waiting**. It can do nothing until an administrator approves it under
  **Administration > Users**. The menu shows how many accounts are waiting.
- You can also create accounts there before the first sign-in.
- A disabled account stays locked even if Access lets the person through. A
  deleted account starts over as waiting.

## Administrators, users and modules

An account is either an administrator or a user.

- **Administrators** may do everything. That cannot be limited.
- **Users** have [planning](planning.md): watchlist, calendar, providers, Discover,
  suggestions, history, cancellation check and title pages. They also see the list of owned
  titles, the list *Wanted* and their own profile. These pages tell whether a title is
  in the library, but not on which server or in which library it is, or what is missing.

Everything else is a module that an administrator switches on for a user. New users have
none.

| Module | Allows |
| --- | --- |
| View the library | files and versions, servers and libraries of a title, gaps, statistics, downloads, activity |
| Sort | start scans and background jobs, assign unclear files, [sort downloads](sorting.md), ask the AI about versions |
| Manage downloads | [search for releases, load them and control SABnzbd](downloads.md); add and remove titles under *Wanted*; [hide gaps](planning.md#hide-gaps) |
| Delete files | [delete versions](sorting.md#delete-versions) and [whole titles](sorting.md#delete-whole-titles), replace files when sorting, delete downloads with their files (needs *Manage downloads* as well). What is deleted is gone for good. |
| Wishes | [wish](planning.md#wishes) for movies, series and seasons |
| Approve wishes | see the wishes of everybody and decide about them |

*Sort*, *Manage downloads* and *Delete files* need *View the library*, which is switched on
with them. A module that is off does not appear in the menu, and its pages and operations
are refused. Changes apply with the next request; nobody has to sign in again. A download
that waits and was confirmed by somebody who lost *Manage downloads* ends without being
handed over.

Settings, quality profile, connections, exports, log output, audit log, reset, accounts and
[media folders](files.md#choose-folders) belong to administrators, and only they see folders
marked as visible to administrators only. No module replaces that.

At least one active administrator always remains.

### Coming from a version with roles

Earlier versions had roles that could be put together freely. The first start of a version
with modules translates them, after a [backup of the database](installation.md#go-back-to-the-image-from-before):

- Administrators stay administrators. Everybody else becomes a user with exactly the
  permissions of the former role as modules.
- Permissions for settings and accounts in other roles end. Nobody becomes an administrator.
- Waiting and disabled accounts stay as they are. Tokens keep working with the permissions
  their role had.

The audit log has an entry `user.migrate` for each account that became a user, with the former role, the modules
and what ended.

## Private and shared

| Private to each account | Shared |
| --- | --- |
| watchlist with status, history, ratings, suggestions, consent to AI, chosen providers, interface language | library, gaps and which of them are hidden, wanted titles, title details |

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
an account and enables a disabled one. The roles are `admin`, `user` and `none`, which sets
it back to waiting. A user can be given modules at the same time; without a list it keeps
those it has, and `none` takes all away:

```bash
docker exec mediamanager /app/mediamanager user set-role you@example.com user sort,wish
```

The names are `library.view`, `sort`, `download`, `delete`, `wish` and `wish.approve`.

## Audit log

**Administration > Audit log** shows who changed what: accounts, settings,
sources, scans, downloads, changes of files, tokens, exports, resets, sign-in links, and refused attempts.
Actions of programs start with `agent.` and carry the name of the token; what only would
have happened is marked as a preview. Names of files are not in the log but under
**Library > File changes**. The log contains no API keys, tokens or names of
releases.

Within ten minutes, repeating the same action, such as starting a scan, is listed
once. Of different refusals of one kind, the first five are listed, followed by a
note. The newest 50,000 entries are kept, also after a reset. Programs have 50,000 of their
own, so they cannot push out what people did. A program that repeats the same action
more than 20 times in ten minutes is noted once more and then not again for a while.
