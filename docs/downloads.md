# Downloads

MediaManager searches through [Prowlarr](https://prowlarr.com/) and loads with
[SABnzbd](https://sabnzbd.org/). Both are optional. It never loads anything by itself:
a person chooses a release and confirms it, or tells a [program](programs.md) to do
exactly that. Finished downloads can be [sorted](sorting.md) into the library.

## Connect

Both programs have to be reachable from the container, for example by their container
names in the same Docker network. Enter address and API key under
**Administration > Settings > Downloads**. The keys are stored encrypted.

| Program | Address, for example | API key |
| --- | --- | --- |
| SABnzbd | `http://sabnzbd:8080` | **Config > General**, *API Key*, not the *NZB Key* |
| Prowlarr | `http://prowlarr:9696` | **Settings > General** |

If SABnzbd answers with *does not know the name it was asked under*, add the name from
the address (`sabnzbd` here) to `host_whitelist` under **Config > Special**.

### Category and target folder

Downloads get a category of their own, `mediamanager` unless you change it. Create it
in SABnzbd under **Config > Categories** and give it a folder. MediaManager does not
create it, and hands nothing over while it is missing, because SABnzbd would silently
use the default category.

The folder should be

- **used by nothing else.** If another program watches the folder for finished
  downloads and moves or renames them, do not choose that folder or one inside of it.
  SABnzbd resolves a relative folder below its folder for completed downloads, so enter
  an absolute path next to it, such as `/data/mediamanager` beside `/data/complete`.
- **below the media directory** that is mounted in MediaManager, under the same path in
  both containers if possible. Otherwise MediaManager cannot find the files later.
- **not part of the library**, so that a media server does not pick up half of a season.

The settings page says where downloads would end up and what is wrong with it. You can
add the folder as a [media folder](files.md#choose-folders) with the role *Downloads*, so
that finished downloads are [sorted](sorting.md).

## Search

**Look for a release** is offered on the page of a title, for seasons and episodes, at
gaps, files and wishes. Without a purpose of its own it looks for what is missing;
**smaller** looks for the same quality in less space and **better** for higher quality
than what is there.

Indexers that know IDs of movies and series are asked by ID, the others by name. The
page explains for every release why it fits or what speaks against it: another title,
year or episode, only a part of it, not smaller, not better, or something your
[quality profile](files.md#quality-profile) rejects. What a release contains is read
from its name, so it is a promise and no fact. Subtitles do not count as a language:
*German.Subbed* has no German audio track.

If the library has something of it already, every release says whether it would be
better, worse, as good or partly both, with the reasons of your quality profile. You can
load a worse one, but it is not what the button suggests.

Searching loads nothing. The result can be used for seven days.

### Change the search term

The results say under **Search term** what the indexers were asked for. Change it there and
choose **Search again** if nothing came up, for example because releases use another title. The
original title and other names of TMDB can be taken over with a click. If an
[AI](configuration.md#ai) is set up, *Ask the AI for terms* suggests more; it gets the names and the
year of the title, and only when you press the button.

- Your own words are asked for once at each indexer, and nothing else is. This counts towards the
  [limits](#limits-of-the-indexers) like any other search.
- Season and episode are added by themselves. If you write them yourself, they are used as they are.
- Letters, digits and simple punctuation are allowed, at most 120 characters. Everything else
  becomes a space, so that no term turns into a command for an indexer.
- Results are compared with the title as always. What only came up because of your words and is not
  certainly the title is marked *Title uncertain*, never counts as fitting, and is only loaded
  after you have confirmed that it is the right one. For a movie, name and year have to agree; a
  series may not have another year.
- **Remember for this title** keeps the words for everybody, also for wishes, the scheduled check and the
  [regular search](#regular-search-for-gaps). These ask for your words and for the real number or name
  in turn, so they do not ask more often. Once something was found, the next question is the same
  again, so that it shows whether it is still offered. A search you start by hand asks for the number first, then
  for your words, and for the real name if those brought up nothing certain.
- The title page shows the words and can forget them. They cannot contain a season or an episode.
- What an administrator remembers for a title that is only in folders for administrators stays
  between administrators and is not used in the background. It is not used any more once
  everybody can see the title.

[Titles TMDB does not know](sorting.md#titles-tmdb-does-not-know) can be searched for on their
page, by hand only. Nothing looks for them by itself, and a download of one is never sorted
without a person, also if you connect the title with TMDB in the meantime.

### Limits of the indexers

Limits are set in Prowlarr and nowhere else: *Query Limit*, *Grab Limit* and their unit
on the page of each indexer. MediaManager reads them together with the real use, which
includes what other programs use through the same Prowlarr.

- Searches in the background, such as for wishes, stop at 90 % of a limit. The reserve
  of 10 % is for people and can be changed.
- Before each hand-over the download limit is checked. If nothing is left, the download
  waits and continues by itself.

## Regular search for gaps

As soon as Prowlarr is set up, MediaManager looks for some of the [gaps](planning.md#gaps) every
day. **Nothing is ever loaded by itself**, neither for administrators nor for programs: what fits
waits until somebody with the module *Manage downloads* chooses and confirms it. Administrators
turn it off or change the amount under **Administration > Settings > Downloads** (20 movies and
seasons per day to begin with, 200 at most).

- New episodes and titles under **Wanted** come first, then older gaps one after the other, the
  one it is longest ago for first. However much is new, every fourth question is for an older one.
- What is not out yet is not searched for. From the day after the release on it is asked for every
  day for two weeks, then after 7, 14 and 30 days and from then on every 60 days.
- If only a few episodes of a season are missing, it asks for the season and for each episode in
  turn, because indexers without IDs only find single episodes by their number. The pauses get
  longer once every episode had its turn.
- Every movie and every season costs one request at each indexer. The
  [limits](#limits-of-the-indexers) are kept together with the scheduled check, wishes and
  searches by hand: the last 10 % always stay free, or your reserve if it is larger, and wishes and
  people come first. A restart or a lost answer gives nothing back.
- It leaves out what is [hidden](planning.md#hide-gaps), titles without TMDB, what the
  search for an approved wish or a download takes care of, and what the last comparison could not check.

With 160 gaps and 20 a day the first round takes about 9 days, or 12 if there are always five new
episodes as well. **Incoming > Gaps** shows how far it is and when it goes on, for people who
manage downloads or approve wishes.

What was found is under **Incoming > On the way**, under *Up to you*, and under **Incoming > Search
results** with the reasons for each release. If much of a season is missing, a release of the
whole season is suggested instead of its episodes; several episodes of a season are one entry.
*None of these* drops the releases for good, and the search for others goes on. A result can be
used for 30 days. It disappears once the title is there or hidden. Searching goes on in
[preview mode](sorting.md#start-with-a-preview).

## Scheduled check

MediaManager can look regularly whether the indexers have something smaller or better than
what is in your library. **It is off** until an administrator turns it
on under **Administration > Settings > Downloads** and says how many movies and seasons it may
check per day (20 to begin with, 500 at most).

- It asks for the largest titles it has never asked for first, then for those it is longest ago
  for, and for none more often than every 30 days. The day's amount is spread over the day.
- Every title costs one request at each indexer. The last 10 % of a limit always stay free, or
  your reserve if it is larger. Before each question the real use is read from Prowlarr, so
  other programs at the same indexers count as well. If an indexer has no limit in Prowlarr,
  only the amount per day applies.
- While somebody searches, or something is searched for a wish, it waits. It also waits if an
  answer got lost, because Prowlarr may still count the question. A restart gives nothing back.
- Folders only administrators see are never asked about.

The result is under **Library > Improvements**, for people with the module *Manage downloads*: what is
there, what was found, why it would be smaller or better by your
[quality profile](files.md#quality-profile), and how much space it would save. The list only
holds as long as the files and the profile are the same. **Nothing is ever loaded by itself**,
and the list has no links: *Search and choose* starts an ordinary search, where you confirm a
release. *Hide* drops an entry until something else is found.

## Load

**Load** hands the release over to SABnzbd. MediaManager fetches the NZB file itself, so
neither the key of Prowlarr nor that of the indexer reaches SABnzbd. A download link may
lead to a public address or to an indexer in your own network, if Prowlarr knows that one
by IP address or by an internal name such as `my-indexer` or `indexer.lan`.

A release is never loaded twice by accident: not by a double click, a lost connection
or a restart in the middle of a hand-over. If it is unknown whether SABnzbd has received
something, the download is *unclear*. MediaManager then looks for it in the queue and
history, and only a person can decide to hand it over again. For the same movie, season
or episode there is only one download at a time.

**Incoming > Queue** shows the queue with speed, remaining size and files, and the history.
With the module *Manage downloads* you can pause, resume, prioritize and remove one job or all.
After every change SABnzbd is read again, and the page shows what it really did.

*Remove* leaves the files that were loaded. *Delete with files* needs the module
*Delete files* as well and first shows what would be deleted. SABnzbd never deletes complete
downloads this way; MediaManager deletes their files itself if they are in a folder with
the role *Downloads*, and leaves them otherwise.

If SABnzbd or Prowlarr does not answer, the last state stays with its age, and searches
and downloads continue as soon as they are back.

## On the way

Whatever is wanted goes through the same steps: **missing or wish → search →
choice → loading → sorting → available**. **Incoming > On the way** lists everything
between the first and the last one, what you have to decide first. The start page, the page
of the title, gaps, wishes and [programs](programs.md) show the same state with the next
step. If something is stuck, the reason stands beside it, with the button that helps or
the permission somebody needs for it.

| State | What it means |
| --- | --- |
| Waiting, *SABnzbd* or *Prowlarr does not answer* | nothing is lost; it goes on once the service is back |
| Hand-over unclear | MediaManager looks in SABnzbd first. If it is not there, a person decides |
| Loading failed | choose another release of the same search, or search again |
| Loaded, but outside the download folders | the folder has no [role](files.md#choose-folders), or is not below the media directory |
| Sorting: up to you | the download is unclear, see [sorting](sorting.md#how-an-entry-gets-its-place) |
| Would be sorted | the end in [preview mode](sorting.md#start-with-a-preview). If another program sorts it, it becomes *Available* |
| Taken by another program, sorted differently than expected, not found again | the file has left the download folder without MediaManager. The trial run shows where it is, if it was found |

What has been sorted leaves the gaps and wishes without a complete scan. After a restart everything goes on where it was.

## Preview mode and deletion by programs

**Administration > Settings > Safety** has three switches. They apply everywhere, and
programs can neither get around nor change them. Only administrators can allow more.

| Switch | Default | Effect |
| --- | --- | --- |
| Preview mode | on, also after an update | No file is moved or deleted, and no media server is asked to scan. Pages and answers show what would have happened, see [sorting](sorting.md). |
| Load in preview mode as well | on; after an update as it was | Downloads are handed over and SABnzbd is controlled even in preview mode. Loading only adds files. Deleting stays a preview. |
| Agents may delete | off | Without it, a program that asks for deletion only gets a preview, even if it has the module for deleting. |

## Wishes

An approved [wish](planning.md#wishes) starts a search, and repeats it every day until
something suitable is found. Somebody with the module *Manage downloads* then chooses a release
under **Incoming > Wishes**. The person who asked sees how far it is, but no names of
releases, programs or people. Somebody with that module sees what was found for a wish and has
to: without that nobody could choose. Who wished for it stays with those who decide.
