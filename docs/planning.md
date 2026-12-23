# Planning

Everything under **Planning** belongs to the signed-in person. See
[accounts](accounts.md#private-and-shared) for what is private and what is shared.
Metadata comes from TMDB, so an administrator has to enter a TMDB key first.

## Watchlist

Mark a title with **Add to watchlist** on any card, or choose a status on its
page:

| Status | Meaning | In the calendar |
| --- | --- | --- |
| Planned | want to watch it | yes |
| Watching | watching it | yes |
| Watched | done with it | yes, new seasons still appear |
| Dropped | not interested any more | no, not even if it is in the library |

The **virtual collection** is something else: it is shared by all accounts and holds
titles the library should get. They are listed as gaps until they are there. Adding
titles to it needs the permission *Manage the virtual collection*. A title can be
on both lists.

## Calendar

Coming episodes, cinema starts and digital releases for the own watchlist, the
library and the virtual collection. Announced movies of a collection you own parts
of appear as well. Episodes of one season that are released on the same day are
combined. Release dates apply to the configured region; if TMDB has none for it,
the first release anywhere is shown.

## Providers

Choose streaming services in two independent columns:

- **Subscribed:** you pay for it. Title pages highlight it, and Discover can be
  limited to it.
- **Want to see:** Discover shows its offer. As long as nothing is marked here,
  your subscriptions are used instead.

The list comes from TMDB for the configured region and is renewed weekly. Plans
with ads and channels booked through another service are grouped with their
provider. If a group is wrong, people with the *Settings* permission can correct it
at the bottom of the page, for everyone. Services that disappear from TMDB are
marked and keep your choice.

## Discover

The whole offer of the chosen providers, with filters for type, genre, year,
rating and a single provider. Titles in the library and those you watched or
dropped are left out unless you change the filter. The counter says how many are
hidden on a page.

**New releases** shows titles released in the last 120 days. TMDB does not know
since when a provider has a title or when it will leave, so neither can be shown.

The search field looks through all of TMDB, whatever the provider.

## Title page

Details, seasons with episodes, coming dates, the own status, and where the title
can be watched: by subscription, free, with ads, to rent or to buy. TMDB provides no
links to the services. Availability data comes from JustWatch.

*In the library* says yes or no. With the permission *View the library*, the page
also shows servers, libraries, owned episodes per season and gaps.
