# Planning

Everything under **Planning** belongs to the signed-in person. See
[accounts](accounts.md#private-and-shared) for what is private and what is shared.
Metadata comes from TMDB, so an administrator has to enter a TMDB key first.

## Start page

It collects what matters to you and stays current while it is open:

- services and folders that do not answer
- what you have to decide, what is on its [way](downloads.md#on-the-way) and what is new
- titles, gaps and the space that could be saved
- your next releases, what you are watching and a few suggestions

You only see what your account allows. Somebody who may only wish finds the own wishes there
with how far they are, but no names of releases, programs or people.

## Search

The field at the top of every page looks through all titles: what is there, on its
[way](downloads.md#on-the-way), wanted or wished for, titles TMDB does not know, and everything else at
TMDB. Press **/** to get there, the arrow keys to choose, **Enter** to open and **Escape** to
close. On a phone it is behind the magnifying glass. **Enter** without a choice shows all
results with buttons for the next step: open it, follow it, search for a release or wish for
it, depending on your [modules](accounts.md#administrators-users-and-modules).

- Small typing errors, umlauts in either spelling and original titles are understood, a
  year (*Glasshouse 2015*), and episodes (*Neon Harbour S02E05*), for which it says whether the
  episode is there if you may view the library.
- What MediaManager knows comes first and at once. TMDB is asked from three characters on and
  only after a pause in typing. It gets the words, but not who typed them. They are kept
  in memory for ten minutes at most and never stored.
- You find what you could see anyway. Titles in folders for administrators and wishes of
  others change nothing in your results. Files cannot be found by their name here; use the filter under
  **Library > Files**.

The fields on the pages *Titles*, *Files*, *Gaps*, *History* and *Statistics* are different: they filter
the list below them.

## Watchlist

Mark a title with **Add to watchlist** on any card, or choose a status on its
page:

| Status | Meaning | In the calendar |
| --- | --- | --- |
| Planned | want to watch it | yes |
| Watching | watching it | yes |
| Watched | done with it | yes, new seasons still appear |
| Dropped | not interested any more | no, not even if it is in the library |

**Incoming > Wanted** is something else: this list is shared by all accounts and holds
titles the library should get. They are listed as gaps until they are there. Adding
titles to it needs the module *Manage downloads*. A title can be on both lists. Its page also takes
the collection of another installation from the file that one saves as *Export sync state*
under **Settings > Other**. That only adds titles.

A history can fill the list for you, see below. What you set yourself always wins:
the history only moves a planned title or a series you are watching forward when
you have watched something since.

A title page also asks what you think of a title: *Favorite*, *I like it* or *Not
for me*. Ratings steer the suggestions and are as private as the list.

## My history

What you have watched, from two sources. No page shows it to anybody else, not even
to administrators. They do assign the accounts on media servers, and whoever has
access to the server can read the database.

### Import a file

MediaManager never signs in to another service for you. You download what the service has
about you and upload that file under **Planning > My history**. Then you see a preview, and
nothing counts before you add it.

| Service | What to download | How it is read |
| --- | --- | --- |
| Netflix | Account > your profile > **Viewing activity** > **Download all**, or `ViewingActivity.csv` from the data copy Netflix sends on request | recognized by itself |
| Trakt | **Settings > Data > Raw Export**: the ZIP file as it is, or only its `watched-history` files | recognized by itself. It names titles by their TMDB number, so there is nothing to look for |
| Prime Video, Disney+, others | the copy of your data, if it has a table of what you watched | as CSV. The page shows the first lines and asks what the columns mean |
| Another MediaManager | **Download as CSV** in the history | as CSV. The columns are chosen already |

Neither Amazon nor Disney describes the format of these files, and nobody has tested
MediaManager with real ones. That is why it asks instead of guessing. Only the title is needed; without a
date, a title counts as watched on an unknown day.

Download the file before you cancel a subscription; afterwards it is hard to get.

Language, separator, encoding and the order of day and month are detected. If the order
stays unclear, the page asks. Limits are 8 MB, 100,000 lines and 10,000 different
titles. The file is read in memory and not kept, so choose it again after a question.

Titles are looked up on TMDB. Exact names are matched automatically. If several
titles share a name, their episodes decide. Everything else waits under **Unclear
titles**: choose what is meant for one name or for all names of a series at once,
search for something else, or leave it out. This can wait; the clear titles are
added first. **Show matches** lists every match with how certain it is, and lets
you change it.

Importing again adds only new entries, and your earlier answers are used again.
Trailers are left out.

### From Jellyfin

An administrator links your account with your Jellyfin account under
**Administration > Users**. From then on, what you watch there is added to your
history several times a day. You can switch that off in the history.

### Status, download and deletion

With *Update my list from the history*, finished titles become *Watched* and series
you started within the last six months become *Watching*. **Download as CSV** gives
you everything. **Delete history** removes all entries, matches, an open import, the
suggestions based on them and what the history put on your list, and stops reading
from Jellyfin. Database copies made before earlier updates still contain it until
newer ones replace them, see [backup](installation.md#backup).

## Suggestions

**For you** is built from your history, list and ratings: titles TMDB recommends
for what you liked, weighted by your genres. Each one says why it is there. Titles
you have watched, dropped, dismissed or that are in the library are left out. Limit
them to your subscriptions or to all services you have chosen. **Not interested**
removes a title for good; you can take it back.

If an administrator has set up AI, a second list is available. It needs your
consent first: titles and genres from your history, list and ratings are sent to the
service that is named there, never dates, names or accounts. Every title in the
answer is looked up on TMDB, and those that do not exist are dropped. You can
withdraw your consent at any time. If the service changes, you are asked again.

**For everyone** shows trending titles, upcoming releases and titles similar to
the library.

## Cancellation check

For every service you subscribe to, the page compares your history and list:

- **Only here:** on none of your other subscriptions and nowhere for free. The
  headline counts those still ahead of you: planned titles, series you are watching
  and series that continue.
- **Also elsewhere:** also on another of your subscriptions or free of charge.
- **Already owned:** in the library.

Offers come from JustWatch through TMDB and are renewed weekly.
They apply to whole titles, so a service may not have every season. Nobody knows how
long a title stays. Check with the service before you cancel.

## Wishes

With the module *Wishes*, title pages let you wish for a movie, a
series or one season, with a note. Titles the library already has and wishes you
already made are refused. Cards in *Discover* and *Suggestions* have a button of their own:
**Add to watchlist** is private and starts nothing, **Wish for it** asks the others. People
with *Approve wishes* decide under
**Incoming > Wishes** and can leave a note; you see the decision there. One decision
counts for everybody who asked for the same thing. Whoever may decide can also decide
about own wishes.

A wish is only a request. If [downloads](downloads.md) are set up, an approval starts a
search; something is loaded only when somebody with the module *Manage downloads* chooses a
release. You see how far it is. They can also add an approved title under
**Wanted**, so that it is listed as a gap.

If the title is [hidden as a gap](#hide-gaps), whoever decides sees that. An approved wish comes
first: the title counts as a gap and is searched for, until the wish is rejected.

A wish nobody has decided about ends by itself as *fulfilled* once everything is there:

- a movie, when the library has it
- a season or a whole series, when the library has every regular episode TMDB lists for it, and
  none is announced. While a season is still running, its wish stays open, so that the rest
  does not need a second one. Every episode counts by its number, specials do not count.

Files only administrators know about fulfil no wish. Approved wishes stay approved: they keep
looking for new episodes.

**Open in Jellyfin** on a title page is there for every account. It does not name the server
or the library.

## Gaps

**Incoming > Gaps** lists seasons, episodes and movies the library does not have, after each
[scan](configuration.md#how-titles-are-matched). MediaManager
[looks for some of them every day](downloads.md#regular-search-for-gaps).

### Hide gaps

What nobody wants can be hidden: an episode, a season, a movie, a whole series or a whole series of
movies. Choose one or more on the page *Gaps* or on the page of the title, with a reason if you
like. It then counts nowhere any more, neither in numbers and statistics nor for
[programs](programs.md), and is never searched for. A season also covers its future episodes, a
whole series its future seasons, a series of movies its future parts.

**Hidden** on the page *Gaps* lists everything with date and reason and shows it again at any time.
It stays hidden through scans, if a file comes and goes, and if TMDB changes the numbers of
episodes. If TMDB replaces an episode by a different one, that one is not hidden, and the list
says so.

Hiding applies to everybody, because the library is shared. It needs the module *Manage
downloads*, like the list *Wanted*: both decide what is searched for and loaded. Everybody who may
view the library sees the list.

## Calendar

![Calendar with coming episodes and movies](images/calendar.webp)

Coming episodes, cinema starts and digital releases for the own watchlist, the
library and the list *Wanted*. Announced movies of a collection you own parts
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
provider. If a group is wrong, administrators can correct it
at the bottom of the page, for everyone. Services that disappear from TMDB are
marked and keep your choice.

## Discover

The whole offer of the chosen providers, with filters for type, genre, year,
rating and a single provider. Titles in the library and those you watched or
dropped are left out unless you change the filter. The counter says how many are
hidden on a page.

**New releases** shows titles released in the last 120 days. TMDB does not know
since when a provider has a title or when it will leave, so neither can be shown.

To look for a title whatever the provider, use the [search](#search) at the top.

## Title page

Details, seasons with episodes, coming dates, the own status, and where the title
can be watched: by subscription, free, with ads, to rent or to buy. TMDB provides no
links to the services. Availability data comes from JustWatch.

*In the library* says yes or no. With the permission *View the library*, the page
also shows servers, libraries, owned episodes per season and gaps.
