# Files and quality

MediaManager can read your media folders and show what is in them: resolution,
codec, HDR, audio tracks and subtitles of every file, which titles exist more than
once and how much space could be saved. All recommendations are suggestions. Reading
changes nothing; moving and deleting files is described under [sorting](sorting.md).

## Mount the media

Add one line to the Compose file with the directory that contains all your media
folders, and restart the container:

```yaml
    volumes:
      - ./appdata:/appdata
      - /path/to/your/media:/data:ro
```

`:ro` mounts it for reading only, which is enough for everything on this page and for the
preview of [sorting](sorting.md). Remove it when MediaManager should move files. Without
this line everything else works as before.

The container runs as the user who owns `/data`, so that it may read files that are
closed to others. If root owns the directory or nothing is mounted, it uses user
65532. To choose yourself, set `MM_UID` and `MM_GID`; `0` is refused. `./appdata` is
handed over to the chosen user at every start; owner and permissions in `/data` stay.

If the media are on a network drive, mount the drive before the container starts.
If it is mounted later, restart the container.

## Choose folders

Administrators open **Administration > Settings > Media folders**, browse the
directory and choose what each folder is for:

| Used for | Effect |
| --- | --- |
| Movies, Series, Documentaries | recognized, assigned to titles, compared |
| Downloads | recognized and offered for [sorting](sorting.md), but does not count as part of the library |
| Other | listed for administrators only; never recognized, no request to TMDB or an AI |

Folders must not overlap, and symbolic links are not followed.

**Visible to administrators only** hides a folder from everybody else: its files do
not appear in lists, numbers, the search or on title pages, and a title that exists
only there counts as not available for them. Tasks and logs do not name the folder.
The switch is on from the start for *Other* and can be used for every folder.

*Stop using this folder* only makes MediaManager forget it, together with the titles
you assigned by hand.

## Reading

Folders are read once a day; the interval can be changed, and **Read folders** starts
it at once. The page shows progress and remaining time. Reading can be cancelled and
continues after a restart where it stopped.

Only new and changed files, recognized by size and time of change, are examined with
`ffprobe`. It reads the beginning of a file and seldom more than a few megabytes. The
first run over a slow network drive can still take hours.

**Files stay listed when in doubt.** If a folder is empty, not mounted, not readable or
misses unusually many files, nothing counts as gone; the page tells what is wrong. An
administrator can take missing files off the list. A single file disappears from the
list when its directory could be read completely and no longer contains it. If you
delete several seasons but leave the empty folder of the series, that looks like a drive
that is not mounted: delete the empty folder too, or take the files off the list.

## Recognition

Names such as `Title (2015).mkv`, `Title S01E02.mkv`, `S01E02-E03`, `1x02` or folders
named `Season 1` are understood, as are `[tmdbid-123]` and `{tmdb-123}`. A media server
that knows the same file helps, but only if the years agree: if the name says 2020 and
the server names a movie from 1998, the server has probably taken a remake for the
original. Then the title is searched by name and year, whatever named the first one. One
year more or less does not matter, and a number at the start of a name or in the title is
no year. If the name is not enough, the file is listed under
**Library > Files > Unclear files**, where you choose the title, or say that it is none.
Your choice stays after the next scan, even if the years differ, and it counts when a file that
is still in the download folder is sorted. This needs the module *Sort*. For what TMDB does
not know you can [enter a title of your own](sorting.md#titles-tmdb-does-not-know), also for
all unclear files of a directory at once.

### Assigned, but not certain

A guess is good enough for a list, but not for a deletion. A file marked *title uncertain*
keeps its title, but nothing is deleted because of it: neither this file nor another version
in its favor. That happens if

- you assigned it by hand and it was moved to a folder that is not clearly that of its title.
  Movies are made again under the same name, so the folder has to name the year, too,
- its own name says another title than its folder, such as `Deep.Ice.2016.mkv` in
  `Glasshouse (2015)`. Short names like `grp-gh.mkv` count as well, unless MediaManager knows
  the name of the download it came from,
- it has no year and several titles have this name. This ends by itself if a media server has
  found the same file under the same path, including the name of the media folder. What lies
  beside it proves nothing.

The page of the file has the button *The assignment is right*. After an update, files without
a year stay uncertain until the folder has been read again.

## Versions

**Library > Versions** lists movies and episodes that exist more than once. These are
never versions of each other:

- samples, trailers and extras,
- parts such as `CD1` and `CD2` or `Part 1` and `Part 2`,
- files whose names or directories say different years, whatever they are assigned to,
  such as a movie and its remake. In doubt they are kept apart, for example a new release
  with its own year in the name,
- different cuts, such as the Director's Cut and the theatrical version,
- an episode and a file with several episodes,
- files in a download folder,
- files much shorter than the movie.

With the module *Delete files* you can [delete versions](sorting.md#delete-versions) here.

## Quality profile

**Administration > Settings > Quality** says what matters to you: resolution, HDR,
audio languages, codec. Among the versions that have all of it,
the smallest is suggested, unless a better one is hardly larger. Every suggestion gives
its reasons and says what would be lost. The possible saving is the size of the other
versions.

There is no suggestion if the lengths differ, a version could not be examined, the
folder was not read completely, or no version fits the profile.

If an [AI](configuration.md#ai) is set up and allowed here, people with the module
*Sort* can ask for its opinion on a title. It receives technical data only, no
titles, file names or folders, and only when somebody presses the button.

## Storage statistics

**Library > Statistics > Storage** shows how much space the libraries take, how that changed, which
titles are the largest and what the files consist of: resolution, codec, HDR and languages, each
by size and by number. Every line leads to its files. Download folders and *Other* do not count. Space
gained by replacing and deleting is the same number as under **Library > File changes**. The page needs the
module *View the library*, and nobody sees a sum that contains a folder for administrators without
being one.

- **Measured once a day**, whether somebody opens the page or not. A day belongs to the time zone of the
  container (`TZ`).
- **Gaps instead of wrong numbers.** If a folder was not mounted or could not be read completely, or
  the last reading is overdue or was interrupted, there is no measurement. A library nothing was ever
  found in is not measured either, because its drive may still be missing. The sum of all libraries has a gap then as well. If you
  start the reading by hand only, there is a measurement for the day of a reading and the one after.
- **Increase per month** compares measurements of the same library. A new library is no increase. If
  nothing was measured for more than a month, the change says since when it counts.
- **Kept:** every day for half a year, then one measurement a week up to two years, then one a month.
  That never changes the increase of a month. Removing a folder keeps its history for the case that it comes
  back, unless it was for administrators only. If you show such a folder to everybody, its history is
  shown as well.
- **Free space and how long it lasts** are for administrators: together with the sizes they would tell
  others what hidden folders take. They come from the file system and are missing if it cannot be
  trusted, such as on network drives that always say the same. The estimate goes on with the increase
  of the last half year and needs two months of measurements of every library on that drive, and a recent
  one of all libraries.

### Take over the history from enhancer

**Library > Statistics > Storage > Take over the history from enhancer** reads the sizes and the confirmed
savings from a copy of its database. Only administrators can do that.

1. Stop enhancer, or copy both files at once while it runs.
2. Take `enhancer.db` from its `appdata`, and `enhancer.db-wal` if it exists. Together they can
   have 256 MB.
3. Choose them and check the preview: which library belongs to which media folder, how many days are new and
   what is left out. Nothing is stored before you confirm.

Days on which MediaManager measured itself stay as they are, and so do files it has deleted and
counted itself. A file that enhancer has both deleted and replaced counts once. If the new file of a
replacement is in a folder for administrators, or in one you leave out, only administrators see
what it saved. A second import only adds what is missing, and the same page removes everything
that was taken over. enhancer and MediaManager may count different files. The jump between them is
therefore no increase. Keys, orders and ratings in the copy are not read, and the copy is deleted
after reading.

## Filters

Several values of a filter are alternatives: *4K* and *1080p* show both. Different filters apply
together. *Unknown* finds files that could not be examined. **With an alternative found** shows
files the [scheduled check](downloads.md#scheduled-check) has something smaller or better for, and
needs the module *Manage downloads*.

## Media server and folders

A title or episode counts as available if a media server or a visible media folder has
it, so a file on the disk closes a gap even before the media server has read it. Where
both disagree, the title page and **Library > Files > Differences to the media server**
explain it. Files the server takes for a title from another year come first there, so that
you can correct them on the server.
