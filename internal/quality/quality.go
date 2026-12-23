// Package quality compares files with what the owner prefers. It says which of
// several versions of the same title could be kept and why. It only suggests:
// nothing here or anywhere else changes a file.
package quality

import (
	"cmp"
	"slices"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Heights are the resolutions that can be chosen.
var Heights = []int{480, 576, 720, 1080, 1440, 2160}

// Codecs are the video formats that can be demanded.
var Codecs = []string{"h264", "hevc", "av1"}

// Profile is what a good file looks like to the owner.
type Profile struct {
	// Height is the wanted number of lines. 0 keeps the best one there is.
	Height int `json:"height"`
	// Exact also rejects more lines than wanted.
	Exact bool `json:"exact"`
	// KeepRange prefers files with high dynamic range if there is one.
	KeepRange bool `json:"keepRange"`
	// Language has to be among the audio tracks, empty for any.
	Language string `json:"language"`
	// KeepLanguages also wants all other languages that one of the files has.
	KeepLanguages bool   `json:"keepLanguages"`
	Codec         string `json:"codec"` // empty for any
	// MinPercent is the difference in size from which the smaller of two good files
	// is preferred to the better one.
	MinPercent int `json:"minPercent"`
	// AI allows asking the language model about versions.
	AI bool `json:"ai"`
}

// Defaults keeps quality and prefers small files.
func Defaults() Profile { return Profile{KeepRange: true, MinPercent: 5} }

// Valid reports whether all values can be chosen.
func (p Profile) Valid() bool {
	return (p.Height == 0 || slices.Contains(Heights, p.Height)) && (p.Codec == "" || slices.Contains(Codecs, p.Codec)) &&
		len(p.Language) <= 3 && p.MinPercent >= 0 && p.MinPercent <= 90
}

// tolerance accepts pictures that lost a few lines at the edges.
const tolerance = 0.99

// sameLength is how much two versions of the same cut differ at most. European
// television runs 4 % faster than cinema.
const sameLength = 0.05

// Codes of notes about a file.
const (
	LowerHeight  = "lowerHeight"  // args: lines it has, lines wanted
	HigherHeight = "higherHeight" // args: lines it has, lines wanted
	NoHeight     = "noHeight"
	LowerRange   = "lowerRange"   // args: range it has, range another file has
	NoLanguage   = "noLanguage"   // args: language
	LostLanguage = "lostLanguage" // args: language
	OtherCodec   = "otherCodec"   // args: codec, codec wanted
)

// Note is one remark with its values for display.
type Note struct {
	Code string
	Args []any
}

// Check compares one file with the profile. others are the versions it competes
// with; what none of them has cannot be demanded.
func (p Profile) Check(f *domain.File, others []*domain.File) []Note {
	var notes []Note
	add := func(code string, args ...any) { notes = append(notes, Note{code, args}) }
	t := f.Tech
	best := func(value func(domain.Technical) int) int {
		n := value(t)
		for _, o := range others {
			n = max(n, value(o.Tech))
		}
		return n
	}

	most := best(domain.Technical.Lines)
	want := p.Height
	if want == 0 || (len(others) > 0 && most < int(float64(want)*tolerance)) {
		want = most
	}
	switch lines := t.Lines(); {
	case want == 0:
	case lines == 0:
		add(NoHeight)
	case float64(lines) < float64(want)*tolerance:
		add(LowerHeight, lines, want)
	case p.Exact && p.Height > 0 && float64(lines)*tolerance > float64(p.Height):
		// Only worth mentioning if another file has the wanted size.
		if len(others) == 0 || slices.ContainsFunc(others, func(o *domain.File) bool { return near(o.Tech.Lines(), p.Height) }) {
			add(HigherHeight, lines, p.Height)
		}
	}
	if p.KeepRange && rangeRank(t) == 0 {
		for _, o := range others {
			if rangeRank(o.Tech) > 0 {
				add(LowerRange, t.Range, o.Tech.Range)
				break
			}
		}
	}
	has := func(f *domain.File, language string) bool {
		return slices.ContainsFunc(f.Tech.Audio, func(a domain.Track) bool { return a.Language == language })
	}
	if p.Language != "" && !has(f, p.Language) && (len(others) == 0 || slices.ContainsFunc(others, func(o *domain.File) bool { return has(o, p.Language) })) {
		add(NoLanguage, p.Language)
	}
	if p.KeepLanguages {
		for _, language := range Languages(others) {
			if language != p.Language && !has(f, language) {
				add(LostLanguage, language)
			}
		}
	}
	if p.Codec != "" && t.Codec != p.Codec && (len(others) == 0 || slices.ContainsFunc(others, func(o *domain.File) bool { return o.Tech.Codec == p.Codec })) {
		add(OtherCodec, t.Codec, p.Codec)
	}
	return notes
}

func near(lines, want int) bool {
	return float64(lines) >= float64(want)*tolerance && float64(lines)*tolerance <= float64(want)
}

// rangeRank orders dynamic ranges. An unknown one counts like none.
func rangeRank(t domain.Technical) int {
	switch t.Range {
	case domain.RangePQ, domain.RangeHLG, domain.RangeDV:
		return 1
	default:
		return 0
	}
}

// Languages returns the audio languages of all files in alphabetical order.
func Languages(files []*domain.File) []string {
	var out []string
	for _, f := range files {
		for _, a := range f.Tech.Audio {
			if a.Language != "" {
				out = append(out, a.Language)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Reasons why versions cannot be compared.
const (
	BlockedLength      = "length"      // their lengths differ, so they can be different cuts
	BlockedUnread      = "unread"      // not all of them were examined
	BlockedUnconfirmed = "unconfirmed" // nobody knows whether all of them are still there
	BlockedProfile     = "profile"     // none of them has everything the profile wants
)

// Reasons for a suggestion.
const (
	ReasonOnlyFit   = "onlyFit"   // the only one with everything the profile wants
	ReasonSmallest  = "smallest"  // the smallest one with everything the profile wants
	ReasonBetter    = "better"    // hardly larger than the smallest one, but better
	ReasonEqualSize = "equalSize" // all the same
)

// Verdict is the result for one file.
type Verdict struct {
	File  *domain.File
	Notes []Note // what speaks against it
	Extra []Note // what it has and the suggested file does not
}

// Suggestion says which version could be kept.
type Suggestion struct {
	Keep    *domain.File // nil without a suggestion
	Reason  string
	Blocked string // why there is no suggestion
	// Saving is the size of the other versions.
	Saving int64
	Files  []Verdict // the suggested one first, then by size
}

// Codes of what other versions have.
const (
	MoreHeight    = "moreHeight"    // args: lines
	MoreRange     = "moreRange"     // args: range
	MoreLanguage  = "moreLanguage"  // args: language
	MoreChannels  = "moreChannels"  // args: channels
	MoreSubtitles = "moreSubtitles" // args: language
	MoreBitrate   = "moreBitrate"   // args: percent
)

// Suggest compares the versions of one title, episode and cut.
func (p Profile) Suggest(files []*domain.File) Suggestion {
	var out Suggestion
	for _, f := range files {
		others := make([]*domain.File, 0, len(files))
		for _, o := range files {
			if o != f {
				others = append(others, o)
			}
		}
		out.Files = append(out.Files, Verdict{File: f, Notes: p.Check(f, others)})
	}
	slices.SortStableFunc(out.Files, func(a, b Verdict) int { return cmp.Compare(a.File.Size, b.File.Size) })
	if len(files) < 2 {
		return out
	}
	if out.Blocked = blocked(files); out.Blocked != "" {
		return out
	}
	var fit []*domain.File
	for _, v := range out.Files {
		if len(v.Notes) == 0 {
			fit = append(fit, v.File)
		}
	}
	if len(fit) == 0 {
		out.Blocked = BlockedProfile
		return out
	}
	keep := fit[0]
	out.Reason = ReasonSmallest
	if len(fit) == 1 {
		out.Reason = ReasonOnlyFit
	}
	for _, f := range fit[1:] {
		if float64(f.Size) > float64(fit[0].Size)*(1+float64(p.MinPercent)/100) {
			break
		}
		switch d := better(f, keep); {
		case d > 0:
			keep, out.Reason = f, ReasonBetter
		case d == 0 && keep == fit[0] && f.Size == keep.Size:
			out.Reason = ReasonEqualSize
		}
	}
	out.Keep = keep
	for i := range out.Files {
		if f := out.Files[i].File; f != keep {
			out.Saving += f.Size
			out.Files[i].Extra = advantages(f, keep)
		}
	}
	slices.SortStableFunc(out.Files, func(a, b Verdict) int {
		switch {
		case a.File == keep:
			return -1
		case b.File == keep:
			return 1
		}
		return 0
	})
	return out
}

func blocked(files []*domain.File) string {
	shortest, longest := 0.0, 0.0
	for i, f := range files {
		switch {
		case !f.Confirmed:
			return BlockedUnconfirmed
		case f.Probe != domain.ProbeOK || f.Tech.Duration <= 0 || f.Size <= 0:
			return BlockedUnread
		}
		if d := f.Tech.Duration; i == 0 {
			shortest, longest = d, d
		} else {
			shortest, longest = min(shortest, d), max(longest, d)
		}
	}
	if shortest < longest*(1-sameLength) {
		return BlockedLength
	}
	return ""
}

func channels(t domain.Technical) int {
	n := 0
	for _, a := range t.Audio {
		n = max(n, a.Channels)
	}
	return n
}

// better compares what the profile does not mention.
func better(a, b *domain.File) int {
	return cmp.Or(cmp.Compare(a.Tech.Lines(), b.Tech.Lines()), cmp.Compare(rangeRank(a.Tech), rangeRank(b.Tech)), cmp.Compare(len(Languages([]*domain.File{a})), len(Languages([]*domain.File{b}))),
		cmp.Compare(channels(a.Tech), channels(b.Tech)), cmp.Compare(a.Tech.BitDepth, b.Tech.BitDepth))
}

// RangeRank orders dynamic ranges for comparisons of releases.
func RangeRank(t domain.Technical) int {
	if t.Range == domain.RangeDV {
		return 2
	}
	return rangeRank(t)
}

// Gains lists what a file would have and none of the others has.
func Gains(f *domain.File, others []*domain.File) []Note {
	if len(others) == 0 {
		return nil
	}
	gains := advantages(f, others[0])
	for _, o := range others[1:] {
		more := advantages(f, o)
		gains = slices.DeleteFunc(gains, func(n Note) bool {
			return !slices.ContainsFunc(more, func(m Note) bool { return m.Code == n.Code && slices.Equal(m.Args, n.Args) })
		})
	}
	return gains
}

// advantages lists what would be lost with a version.
func advantages(f, keep *domain.File) []Note {
	var out []Note
	add := func(code string, args ...any) { out = append(out, Note{code, args}) }
	if lines := f.Tech.Lines(); float64(lines)*tolerance > float64(keep.Tech.Lines()) {
		add(MoreHeight, lines)
	}
	if rangeRank(f.Tech) > rangeRank(keep.Tech) || (f.Tech.Range == domain.RangeDV && keep.Tech.Range != domain.RangeDV) {
		add(MoreRange, f.Tech.Range)
	}
	kept := Languages([]*domain.File{keep})
	for _, language := range Languages([]*domain.File{f}) {
		if !slices.Contains(kept, language) {
			add(MoreLanguage, language)
		}
	}
	if n := channels(f.Tech); n > channels(keep.Tech) {
		add(MoreChannels, n)
	}
	var seen []string
	for _, s := range f.Tech.Subtitles {
		if s.Language != "" && !slices.Contains(seen, s.Language) && !slices.ContainsFunc(keep.Tech.Subtitles, func(k domain.Track) bool { return k.Language == s.Language }) {
			seen = append(seen, s.Language)
			add(MoreSubtitles, s.Language)
		}
	}
	// Bit rates only compare within one codec.
	if a, b := f.Tech.VideoBitrate, keep.Tech.VideoBitrate; f.Tech.Codec == keep.Tech.Codec && b > 0 && a > b+b/4 {
		add(MoreBitrate, int(100*(a-b)/b))
	}
	return out
}
