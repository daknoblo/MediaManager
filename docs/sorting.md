# Sorting downloads and deleting files

MediaManager can move finished downloads into your library and delete versions you no
longer need. **After installing or updating it only shows what it would do.** Files are
changed once an administrator has switched the preview mode off.

There is no trash. Whatever is deleted is gone at once and for good.

## Start with a preview

1. Mount your media as described under [files](files.md#mount-the-media). `:ro` is enough.
2. Give the folder SABnzbd puts finished downloads in the role *Downloads*, and your
   libraries the roles *Movies*, *Series* or *Documentaries*. Choose the folder that
   directly contains the directories of the downloads: if SABnzbd makes one for every
   category, such as `complete/movies`, choose each of these.
3. Enter the TMDB key if it is missing. Without it no title is recognized.

New entries of the download folder now appear under **Incoming > Sort**, each with title,
target and certainty. Nothing is moved. If another program still sorts your downloads,
let it continue: **Administration > Trial run** shows for every file where MediaManager wanted
it and where it is now.

| Result | Meaning |
| --- | --- |
| Same | exactly where MediaManager wanted it |
| Other file name | same directory, other name |
| Other subdirectory, title directory or media folder | look at these before you switch over |
| Sorted nevertheless | MediaManager wanted to leave or delete it, but it is in the library |
| Not found | deleted, or in a place that is no media folder |
| Being looked for | it disappeared a moment ago and has not been found yet |

For half an hour MediaManager looks for the file itself, in directories that are called
like the title. In any other place only the next scan finds it, so read the folders once a
day at least. What MediaManager has sorted itself is not compared.

## Switch over

1. Look through the trial run. Everything that differs should have a reason you know.
2. **Stop the other program.** Two programs that sort the same folder get in each
   other's way. No file is lost, but some end up where nobody expects them.
3. Remove `:ro` from the media line in the Compose file and restart. The user the
   container runs as has to be allowed to write, see [below](#permissions).
4. As an administrator, open **Administration > Settings > Safety**, switch the preview
   mode off and confirm it.
5. Sort a few entries by hand. Switch the automation on when you trust the results.

The preview mode can be switched on again at any time. What has been confirmed but not
begun then waits; a file that is being moved at this moment is finished.

## How an entry gets its place

MediaManager looks into the download folders every minute and does not rely on messages
from the drive, which network drives do not send. An entry is complete when

- SABnzbd says so, for downloads it still knows, or
- nothing has changed for ten minutes (adjustable) and no file looks unfinished.

Names are understood like in the [library](files.md#recognition). Titles come from TMDB;
the title a download was requested for counts as well. The target is
`Title (Year)/file` for movies and `Title (Year)/Season 01/file` for episodes.
Directories that exist already are used, whatever they are called. **File names stay as
they are.** Subtitles, NFO files and pictures of the same name go with their video.

What is doubtful waits for a decision: several titles fit, the year or the episode is
unknown, the name says another year than the title, the length does not fit, there is an
archive, a disc or more than one title, no folder fits, or the library has it already. On
the page of the entry you choose title, folder and directory, and for every file whether it
moves, stays or is deleted. *Leave it here* keeps the entry where it is until something
about it changes.

### Titles TMDB does not know

Rare documentaries and home-made recordings are sorted by hand. Open the entry and use
**Sort by hand, without TMDB**: kind, library, title and, if you like, the year. The names of
the files fill in what they say. While you type, existing directories are suggested, so that
nothing is created twice. *Show target* moves nothing yet; you see every target first and
confirm it with *Sort*. If you change a target there, or it is another one by then, it is
shown once more.

- The rules are the same: file names stay, each title gets a directory of its own, and
  episodes go into the directory of their season. Nothing is ever overwritten, and a
  directory with files of another title is refused.
- Several files, or several downloads you tick, are one series. Those without a number in
  their names are counted in order; you can change the numbers.
- The title then appears under **Library > Titles**, marked *not on TMDB*, with a page of its
  own. It has no gaps and leads to no suggestions, whatever a media server takes it for.
  Releases are only [searched for by hand](downloads.md#change-the-search-term). Nothing is deleted because of its files, so they have no versions either.
- New downloads with this name, and new files in its directory, are recognized. They are
  **never sorted without a person**, whatever the automation is set to.
- Files that are in the library already get such a title under
  **Library > Files > Unclear files**. They stay where they are.

If TMDB knows it after all, connect it on its page. The files stay where they are. Whether
the episodes are the same as at TMDB is not certain then, so nothing is deleted because of
these files until you confirm each on its page. If you remove a media folder from
MediaManager and add it again, your decisions about its files are forgotten, this doubt
included.

Afterwards MediaManager offers to give the directory its new name, and shows every file
before it moves anything. It does not do that if something is in the way. If other titles
are in one of the directories, it either refuses or takes only the files of this title along.

### The library has it already

This is recognized by title and episode, not by the file name. The new file is compared
by your [quality profile](files.md#quality-profile): better, worse, equal, or not
comparable. **Incoming > Sort** shows the result before you open an entry.

| Choice | What happens |
| --- | --- |
| Keep both | the new file is put next to the other, with a number if the name is taken |
| Replace | the new file is moved and checked first, only then the old one is deleted |
| Discard | the new file is deleted, the library stays as it is |

*Replace* is not offered if the old file has something the new one lacks, such as a
second episode, or if the new one could not be examined or is clearly too short, and
*Discard* not in the opposite case. Files that stand for several episodes are compared by the
length of each. If the title of one of the files is
[uncertain](files.md#assigned-but-not-certain), neither is offered. If the names of the two files say different years,
neither is offered: they are probably two movies with the same name. MediaManager also
remembers the name a file had as a download, whoever sorted it, so neither the year nor a
cut such as *Director's Cut* is forgotten if you keep both. *Replace* and *Discard* need the
module *Delete files* and a confirmation.

## Automation

**Administration > Settings > Sorting**. Everything here is off at first.

- **Sort automatically:** moves entries in which every file is at least as certain as the
  threshold (90 %). Whatever the library has already always waits for a person.
- **Delete remainders as well:** deletes what is certainly worthless next to a video that has
  arrived safely: short samples, pictures of the release, notes, link files, checksums and
  repair data, if they are in the directory of that video and the directory is named after
  it. Never episodes, movies, archives or anything unknown, and nothing at all if the AI
  recognized the title.
- **Ignore:** entries with these words or patterns, such as `*.iso`, are ignored.
- **Notes about folders:** what a folder is for, in your words.
- **AI:** if an [AI](configuration.md#ai) is set up and allowed here, it is asked about
  names nobody else understands. It receives names of the files, your hint, the folder
  notes and the paths of your libraries, but nothing about folders that only administrators
  see. Its answer counts only
  if TMDB knows the title, and it never leads to a deletion. For anything else it only fills
  in the form for sorting by hand: kind, title and library.
- **Have media servers read again afterwards:** tells your Jellyfin servers which files are
  new or gone, once for everything that was sorted within two minutes. A server that does
  not know this request reads its libraries completely. Some minutes later MediaManager
  reads the library of the server again.

### Take over from AutoFileMover

**Administration > Settings > Sorting > Take over from AutoFileMover** reads folder notes, patterns,
threshold and AI hint from a copy of its database (`autofilemover.db`, and
`autofilemover.db-wal` if it exists). You see what was found before anything is saved.
The original is not touched, and the automation stays off.

## Delete versions

**Library > Versions** offers the versions of a movie or episode for deletion. You see
first what goes and what stays, and confirm it within 15 minutes. One version that could
be examined and is about as long as the title always remains. Right before a file is
deleted, MediaManager checks again that it is still the file you saw, that the one that
stays is there, and that their names do not say different years. A file whose [title is uncertain](files.md#assigned-but-not-certain)
neither goes nor counts as the one that stays until you confirm the assignment. The same is true if a file is called
like something else than its title and the others, such as a spin-off in the directory of its series, or has two titles in its name. A
translation is only known if it is the one in your language or the original. If TMDB does
not know the length of a title, look twice: two halves of a movie with unusual names can then
look like two versions.

## Delete whole titles

The page of a title and **Library > Clean up** offer to delete a whole movie, a whole series or one
season, also of titles TMDB does not know. This needs the module *Delete files* and a person who is signed
in: programs cannot do it, whatever they are allowed to do otherwise, and nothing is ever deleted by
a schedule. There is no recycle bin.

1. You see every single file with its size, what stays and why, and who else may mind: a wish of yours, somebody
   who still wants the title (only those who decide about wishes read that it is a wish), or that it is marked to be kept. Nothing has happened yet.
2. You confirm within 10 minutes. For a whole series, more than 10 files or more than 100 GB you type the
   title, for several titles the number of files. One plan can have 20 titles and 1,500 files.
3. Right before the first file goes, MediaManager works out again what belongs to the title and compares
   every file with what you saw: size, time and parts of its content. If a single one is different, nothing
   is deleted. Each file is compared once more when its turn comes, and if one is different then,
   the rest stays.

**Only what certainly belongs to the title goes:**

- movies and episodes whose assignment you have confirmed, or whose name has the number of TMDB, or is that of the
  title, if TMDB knows no other title of this name, in neither language and not in the years before and after.
  Movies need the year as well. That a media server says so is not enough.

  The number at a directory counts for the files in it that are called like the title or say nothing, such as
  `movie.mkv`, but not below a directory of something else, such as a spin-off. A file with two titles in its name,
  such as a double feature, is none of them. If a file was sorted without a person, the name it was downloaded with
  has to say the same. Everything else is listed as uncertain, with a link to the page where you can confirm it.
- subtitles, `.nfo` files, pictures and trailers with exactly the name of such a file, followed by nothing but a
  language or what it is, such as `Example (2015).de.forced.srt`
- in a directory that is named after the title: pictures and descriptions with the usual names, such as `poster.jpg`,
  and videos in a directory that is only there for extras, such as `Extras`, `Featurettes`, `Trailers`
  or `Samples`. They stay if anything else is there that could be a movie or an episode, also an
  image of a disc, an archive or a large unknown file.

A video stays if it is assigned to something else, has a year or an episode in its name, is
large or is in a directory like `Shorts` or `Other`. A file whose name speaks of another season as well, such as
`S01E10-S02E01`, only goes with the whole series.

Directories are never deleted with what is in them. They are removed one by one, only if they are empty and
only up to the directory of the title. Links are not followed.

**Nothing is deleted** while the title is loaded or sorted, while its library is being read or could not be read
completely, in preview mode, if you lose the permission in between, or if the media are mounted for reading only.
Then the plan ends, and a file that was about to go gets its name back. Unlike other changes it does not
go on later. After a restart or a lost connection it goes on only if less than an hour has passed. If a drive goes away in
the middle, MediaManager waits for a day to give back a file it had begun with. Later **Library > File changes** offers that.

What was deleted is under **Library > File changes**, and your media servers are told. So that a title does not come back
as a gap, it is hidden there unless you choose otherwise; **Gaps > Hidden** takes that back. An approved wish comes
first: the title is searched for again.

## Clean up

**Library > Clean up** lists titles you can perhaps do without, each with its reason. Nothing is chosen for you.

| Reason | Means |
| --- | --- |
| Watched | you have watched all of it, more than half a year ago |
| Never watched | you have never watched it and it is there for more than a year |
| Abandoned | you have begun the series and not gone on for half a year, or dropped it |
| Rated badly | below 5.5 at TMDB with at least 50 votes, or not for you |
| Very large | a movie from 30 GB or a series from 150 GB |

*Watched* only ever means you, and nobody sees what others have watched. If your account is not linked with
Jellyfin or the last answer is older than three days, nothing follows from what you have **not** watched, and the
page says so.

What you or somebody else still wants is not suggested: a title on a watchlist or marked as *Watching*, a favorite, an open or
approved wish, a series somebody has watched in the last three months, and everything under *Wanted*. If you delete such
a title from its own page, you read that somebody else still wants it, but not who, why or how many. With only
two accounts you can guess who it is, but not what they have done. People who watch with a Jellyfin account that
is not linked with an account here are unknown to MediaManager.

**Keep** takes a title off the list for everybody and for good, until somebody takes that back under *Kept*.
Administrators can leave out whole libraries under **Settings > Media folders** with *Never suggest for cleaning up*.

## Delete downloads

Finished downloads are deleted under **Incoming > Queue** with *Delete with files*. That
includes everything in the directory of the download. If the directory is not named after
the download or another download ended there as well, the files stay.

## What can go wrong

**Library > File changes** lists every file that was moved or deleted, when, and for whom. Above
the list it says how much space that has brought: by replacing files, less what the new ones
take, by deleting further versions, and by deleting downloads and remainders, altogether and by
month. It is worked out from the log of the changes, so previews do not count, and a factory
reset begins at zero.

Every step is written down before it begins. After a crash, a restart or a lost
connection MediaManager looks at the drive, then finishes the step or takes it back. Until
then a file can have a name that starts with `.mm-` and contains its own name. Never delete
such files yourself: they can be the only copy. If one is left, because its directory was
renamed or an older database restored at that moment, the next scan finds it, and
**Library > File changes** offers to give it its name back.

- Nothing is ever overwritten. If the name is taken at the last moment, the file stays
  where it is. Network drives of Windows and Samba do not promise that when a file is
  renamed, so there it gets its new name as a second one before the old one goes. If the
  drive does not know second names either, a small text file keeps the name free for a
  moment. Then a gap of some milliseconds remains for a program that writes into this file.
- A file only goes to its target complete. Between two drives it is copied, read again
  and compared before the original is deleted.
- If a file changes or disappears between your decision and the move, the step stops.
- Directories are only removed if they are empty.

| Message | What to do |
| --- | --- |
| The media are mounted for reading only | remove `:ro`, restart |
| No permission | see below |
| The drive cannot move without the risk of overwriting | move the file yourself, and please report which kind of drive it is |
| The drive does not answer | nothing; it continues by itself |

### Permissions

The container runs as the owner of `/data`, or as `MM_UID` and `MM_GID`. This user has to
be allowed to write in the download folders and libraries. On a network drive that is
decided by the options of the mount, such as `uid`, `gid`, `file_mode` and `dir_mode`.
Downloads and libraries should be below the same mount. Otherwise every file is copied.

If you want to be sure that nothing can change your media, keep `:ro`. The preview mode is
then complete, and sorting and deleting are not offered.
