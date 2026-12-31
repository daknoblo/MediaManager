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

## Media server and folders

A title or episode counts as available if a media server or a visible media folder has
it, so a file on the disk closes a gap even before the media server has read it. Where
both disagree, the title page and **Library > Files > Differences to the media server**
explain it. Files the server takes for a title from another year come first there, so that
you can correct them on the server.
