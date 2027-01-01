# Access for programs

Programs, such as an AI agent or a script, can use MediaManager in two ways:

| Interface | Address |
| --- | --- |
| [MCP](https://modelcontextprotocol.io/) (Streamable HTTP, stateless) | `http://mediamanager:8081/mcp` |
| HTTP with JSON | `http://mediamanager:8081/api/v1`, described in `/api/v1/openapi.yaml` ([source](../internal/api/openapi.yaml)) |

Both offer the same operations and both need a token. They have a port of their own
that shows no pages, and the port of the pages does not offer them.

> [!IMPORTANT]
> Never publish port 8081, neither in Compose nor through a tunnel. Programs reach it
> through the Docker network they share with MediaManager.

## Create a token

Open **Profile > Access for programs**, enter a name and choose [modules](accounts.md#administrators-users-and-modules). The token is
shown once; MediaManager only stores a hash of it.

- A token acts for its owner. Only modules that **both** the token and the owner have are
  effective, so it can never do more than you. What you lose, it loses at once.
- You can choose from your own modules. Deleting files and approving wishes are off until you
  switch them on. **Change modules** changes them later; the program keeps its token.
- Your history, watchlist and suggestions stay closed unless you tick the box.
- Settings, accounts, tokens and the switches for
  [preview mode and deletion](downloads.md#preview-mode-and-deletion-by-programs) are
  out of reach for every token. Folders that only administrators see stay hidden, even
  if the token belongs to an administrator.
- A token ends when you revoke it. It stops working while its owner is disabled or
  waiting. Administrators see and revoke all tokens under **Administration > Users**.

Everything a program changes, and everything it is refused, is in the
[audit log](accounts.md#audit-log) with the name of the token.

## Connect

With a client that speaks MCP over HTTP:

```json
{
  "mcpServers": {
    "mediamanager": {
      "type": "http",
      "url": "http://mediamanager:8081/mcp",
      "headers": { "Authorization": "Bearer mm_…" }
    }
  }
}
```

Behind an MCP gateway, enter the same address and token as a backend there. The tools
have no prefix of their own, so the gateway can add the one it uses. If several people
use the gateway with one token, all of them act as its owner: create the token with an
account made for that, and leave personal data off.

With `curl`, from a container in the same network:

```bash
curl -H "Authorization: Bearer mm_…" http://mediamanager:8081/api/v1/overview
```

If the container is reached under another name than `mediamanager`, add it to
`MM_ALLOWED_HOSTS`.

## How answers work

- **Long operations** return a `task_id` that `get_task` explains. `search_releases`
  waits up to 20 seconds for a result and otherwise says how to ask later. No call takes
  longer than 40 seconds.
- **Lists** come in pages with a `next_cursor`. An answer has at most 4 MB, which fits
  models with a context of a million tokens. For smaller ones set `MM_API_MAX_BYTES`, or
  use `limit`.
- **Nothing happened** is an answer too: `"executed": false` with a reason.
- **How far something is:** `list_progress` returns the same
  [chain](downloads.md#on-the-way) as the interface: step, state, reason, and in
  `next_operation` what leads on. `get_title`, `list_gaps` and `list_wishes` contain it as well.
- **What is missing:** `list_gaps` leaves out what people have
  [hidden](planning.md#hide-gaps). With `hidden` it lists that instead, with the reason. Programs
  cannot hide anything. What the [regular search](downloads.md#regular-search-for-gaps) has found
  shows up in `list_progress` as a choice to make.
- **Other words:** `search_releases` takes a `term`, can keep it with `remember_term` and drops it
  with `reset_term`, like [people](downloads.md#change-the-search-term) do. With `own_id` it
  searches for a title TMDB does not know. Releases with the note `ownTerm` may be another title:
  they never count as fitting, and `request_download` only takes them with `is_title`, which says
  that a person has checked it.
- **Smaller or better:** `list_improvements` returns what the
  [scheduled check](downloads.md#scheduled-check) has found. Its releases have no number:
  `search_releases` finds the current ones. `get_overview` says how much space replacing and
  deleting has gained.
- **Deciding:** `list_review_items` shows downloads that need a decision and files whose
  title is unclear. `resolve_review_item` chooses the title, sorts the download or leaves
  it. The rules are those of the [interface](sorting.md). `own_title` names what TMDB does not
  know; such titles have an `own_id` instead of a `tmdb_id`. Sorting one takes two steps: the
  first call shows where it goes and returns a `plan_id`, the second one with `item_id` and
  `plan_id` does it.
- **Deleting** takes two steps: `preview_removal`, or `resolve_review_item` when it would
  replace or discard something, returns a `plan_id`. `execute_removal` carries out exactly
  this plan within 15 minutes, once. The last version of a movie or episode never goes.
  Whole titles can only be deleted by a person who is signed in, whatever a token is allowed to do, and the list
  *Clean up* is not offered to programs, because it rests on what its reader has watched.
- Tools are marked as read-only or destructive, so that a client can ask before it uses
  them.
- Names of releases and files are chosen by strangers. The tools say so, but a language
  model can still be fooled by them. That is why nothing is deleted by default and why
  each download is a call of its own.
- A token can make 600 requests per minute and 16 at the same time. One request is one
  call; batches are refused.
