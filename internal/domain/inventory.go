package domain

import (
	"slices"
	"time"
)

// FolderRole says what a media folder is for.
type FolderRole string

const (
	RoleDownload FolderRole = "download"
	RoleMovies   FolderRole = "movies"
	RoleSeries   FolderRole = "series"
	RoleDocs     FolderRole = "docs"
	RoleOther    FolderRole = "other"
)

// FolderRoles is the complete list in display order.
var FolderRoles = []FolderRole{RoleMovies, RoleSeries, RoleDocs, RoleDownload, RoleOther}

// Valid reports whether r is a known role.
func (r FolderRole) Valid() bool { return slices.Contains(FolderRoles, r) }

// Library reports whether files of the folder belong to the library. Downloads
// are not sorted yet, and other files are nobody's business.
func (r FolderRole) Library() bool { return r == RoleMovies || r == RoleSeries || r == RoleDocs }

// Folder is a media folder below the root.
type Folder struct {
	ID   int64
	Path string // below the root, separated by slashes
	Role FolderRole
	// AdminOnly hides the folder and everything in it from everybody who is not
	// an administrator.
	AdminOnly bool
	CreatedAt time.Time
	// ScannedAt is the last time the whole folder could be read, AttemptedAt the
	// last try. Problem says why the last try was not complete.
	ScannedAt   time.Time
	AttemptedAt time.Time
	Problem     string
}

// Reasons why a folder could not be read completely. In each case the known files
// stay.
const (
	ProblemRoot     = "root"     // the root is not mounted
	ProblemMissing  = "missing"  // the folder is not there
	ProblemDenied   = "denied"   // no permission
	ProblemLink     = "link"     // a symbolic link is in the way
	ProblemTimeout  = "timeout"  // the file system does not answer
	ProblemIO       = "io"       // any other error
	ProblemEmpty    = "empty"    // nothing is left where files were before
	ProblemPartial  = "partial"  // some directories could not be read
	ProblemVanished = "vanished" // suspiciously many files are gone at once
)

// FileKind says what a video file is.
type FileKind string

const (
	FileMovie   FileKind = "movie"
	FileEpisode FileKind = "episode"
	FileSample  FileKind = "sample"
	FileTrailer FileKind = "trailer"
	FileExtra   FileKind = "extra"
	FileOther   FileKind = "other"
)

// Main reports whether the file is a movie or an episode itself and not something
// that comes with one.
func (k FileKind) Main() bool { return k == FileMovie || k == FileEpisode }

// FileName is what the name and place of a file say about it.
type FileName struct {
	Kind     FileKind `json:"kind"`
	Title    string   `json:"title,omitempty"`
	Year     int      `json:"year,omitempty"`
	AltTitle string   `json:"altTitle,omitempty"` // a second reading of the title
	AltYear  int      `json:"altYear,omitempty"`
	// The years the file itself and its directory speak of, to compare them with a title.
	OwnYear   int    `json:"ownYear,omitempty"`
	AboveYear int    `json:"aboveYear,omitempty"`
	Reissue   bool   `json:"reissue,omitempty"` // OwnYear can be that of a new release
	Season    int    `json:"season,omitempty"`  // -1 if unknown
	Episodes  []int  `json:"episodes,omitempty"`
	Edition   string `json:"edition,omitempty"` // codes of cuts, joined by "+"
	// Part numbers the files a movie is split into. MaybePart is a number that
	// belongs to the title just as well.
	Part      int    `json:"part,omitempty"`
	MaybePart int    `json:"maybePart,omitempty"`
	TMDBID    int64  `json:"tmdbId,omitempty"`
	Source    string `json:"source,omitempty"` // bluray, web, ...
	// Doubt is the reason why the name alone is not enough.
	Doubt string `json:"doubt,omitempty"`
}

// Reasons why a person has to look at a file.
const (
	DoubtTitle     = "title"     // no usable title in the name
	DoubtEpisode   = "episode"   // no number of an episode
	DoubtDate      = "date"      // a date instead of a number
	DoubtUnknown   = "unknown"   // TMDB does not know the title
	DoubtAmbiguous = "ambiguous" // several titles fit
	DoubtYear      = "otherYear" // what fits otherwise is from another year
	DoubtMoved     = "moved"     // a person had decided about a file that looks like this one

	// DoubtPopular goes with a title: it is the best known one of several. The file counts as
	// that title, but nothing is deleted because of it.
	DoubtPopular = "popular"
	// DoubtConnected goes with a title of TMDB that a person has named before TMDB was asked.
	// Only a person can say that the file really is that, and no scan finds a proof.
	DoubtConnected = "connected"
)

// FileMatch is the state of the assignment to a title.
type FileMatch string

const (
	FileNew      FileMatch = "new"     // not looked at yet
	FileFound    FileMatch = "found"   // assigned automatically
	FileManual   FileMatch = "manual"  // assigned by a person
	FileReview   FileMatch = "review"  // unclear
	FileIgnored  FileMatch = "ignored" // a person says it is no title
	FileUnneeded FileMatch = "none"    // samples, extras and other folders
)

// Assigned reports whether the file belongs to a title.
func (m FileMatch) Assigned() bool { return m == FileFound || m == FileManual }

// ProbeState is the state of the technical data.
type ProbeState string

const (
	ProbeNone   ProbeState = ""       // not examined yet
	ProbeOK     ProbeState = "ok"     //
	ProbeFailed ProbeState = "failed" // the file is the problem
	ProbeRetry  ProbeState = "retry"  // the connection is the problem
)

// Dynamic ranges.
const (
	RangeSDR = "sdr"
	RangePQ  = "pq"
	RangeHLG = "hlg"
	RangeDV  = "dv"
)

// Track is an audio track or a subtitle.
type Track struct {
	Codec    string `json:"codec,omitempty"`
	Profile  string `json:"profile,omitempty"`
	Language string `json:"language,omitempty"` // two letters where possible
	Channels int    `json:"channels,omitempty"`
	Layout   string `json:"layout,omitempty"`
	Bitrate  int64  `json:"bitrate,omitempty"`
	Atmos    bool   `json:"atmos,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

// Technical is what the content of a file says about it.
type Technical struct {
	Duration     float64 `json:"duration,omitempty"` // seconds
	Codec        string  `json:"codec,omitempty"`
	Width        int     `json:"width,omitempty"`
	Height       int     `json:"height,omitempty"`
	Range        string  `json:"range,omitempty"` // empty if unknown
	BitDepth     int     `json:"bitDepth,omitempty"`
	FPS          float64 `json:"fps,omitempty"`
	Interlaced   bool    `json:"interlaced,omitempty"`
	Bitrate      int64   `json:"bitrate,omitempty"` // of the whole file
	VideoBitrate int64   `json:"videoBitrate,omitempty"`
	Audio        []Track `json:"audio,omitempty"`
	Subtitles    []Track `json:"subtitles,omitempty"`
}

// Lines is the height the picture would have without cropped bars, which makes
// formats comparable: 1920×800 is as good as 1920×1080.
func (t Technical) Lines() int { return max(t.Height, t.Width*9/16) }

// File is a video file in a media folder.
type File struct {
	ID        int64
	FolderID  int64
	Folder    string // path of the folder
	Role      FolderRole
	AdminOnly bool
	Path      string // below the folder
	Size      int64
	ModTime   time.Time
	FirstSeen time.Time
	LastSeen  time.Time
	// Confirmed is false if the last scan could not tell whether the file is
	// still there.
	Confirmed bool
	// Origins are the paths the file had before it was sorted, below their media folder. They are
	// only good for telling files apart and are never shown: they can be in hidden folders.
	Origins []string

	Name   FileName
	Parser int // version of what read the name
	Match  FileMatch
	Reason string // why a person has to look at it
	// Settled is where the file was, below its folder, when a person said which title it is.
	// Empty if nobody did, or nobody knows where it was.
	Settled string
	// Unsure is set if several titles have this name and the best known one was taken.
	Unsure bool

	// The title and, for series, the episodes the file is assigned to.
	TitleKind     string
	TMDBID        int64
	TitleName     string
	TitleYear     int
	TitleOriginal string // the name in the original language
	Poster        string
	Runtime       int // minutes, as TMDB says
	Season        int
	Episodes      []int

	Probe      ProbeState
	ProbeError string
	Tech       Technical
}
