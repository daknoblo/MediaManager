package releases

import (
	"cmp"
	"slices"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
)

// Codes of notes about releases, besides those of the quality profile.
const (
	OtherTitle   = "otherTitle" // args: title it has
	OtherYear    = "otherYear"  // args: year it has, year wanted
	OtherSeason  = "otherSeason"
	OtherEpisode = "otherEpisode"
	NoEpisode    = "noEpisode"   // the name has no number
	WholeSeason  = "wholeSeason" // more than wanted
	OnlyPart     = "onlyPart"    // less than wanted
	OtherCut     = "otherCut"
	Recorded     = "recorded"
	NoSize       = "noSize"
	NotSmaller   = "notSmaller" // args: bytes more, or 0
	HardlySmall  = "hardlySmaller"
	NotBetter    = "notBetter"
	TooSmall     = "tooSmall" // cannot be the whole thing
	ExtraFile    = "extraFile"
	OwnTerm      = "ownTerm" // it only came up because of a term, and nothing proves that it is the title

	Smaller      = quality.Smaller // args: bytes
	Larger       = quality.Larger  // args: bytes
	FitsProfile  = "fitsProfile"
	SeveralParts = "several" // languages are not named
	NameDiffers  = "nameDiffers"
	Compressed   = "compressed"
	OnlyWritten  = "onlyWritten" // args: language that is in the subtitles, but cannot be heard
)

// Goal is what somebody looks for.
type Goal struct {
	Purpose  domain.Purpose
	Series   bool
	Scope    domain.Scope
	Names    []string // all names of the title
	Year     int
	Original string // language
	Minutes  int    // length of the movie or of all wanted episodes, 0 if unknown
	Have     []*domain.File
	Profile  quality.Profile
}

// Verdict says whether a release is worth loading.
type Verdict struct {
	Fits    bool
	Against []quality.Note
	For     []quality.Note
	Hints   []quality.Note // worth knowing, but no reason against it
	Saved   int64          // bytes, negative if it is larger than what is there
	Release Release
}

const minimum = 20 << 20 // bytes

// thin is the size per hour below which a picture of a height is compressed a lot.
var thin = map[int]int64{2160: 1800 << 20, 1440: 1000 << 20, 1080: 700 << 20, 720: 350 << 20}

func (g Goal) size() int64 {
	var n int64
	for _, f := range g.Have {
		n += f.Size
	}
	return n
}

// AssessFound judges a release that only came up because of a term somebody has chosen, or
// that nobody can identify. Its name has to be certain then.
func (g Goal) AssessFound(name string, size int64) Verdict {
	v := g.Assess(name, size, false)
	if !g.Certain(v.Release) {
		v.Against = append([]quality.Note{{Code: OwnTerm}}, v.Against...)
		v.Fits = false
	}
	return v
}

// Certain reports whether the name of a release says by itself that it is the title. Several
// movies have the same name, so that they need the year as well. Releases of series mostly have
// none, but another one means another series.
func (g Goal) Certain(r Release) bool {
	if !g.named(r) {
		return false
	}
	if r.Year == 0 {
		return g.Series
	}
	return g.Year > 0 && r.Year >= g.Year-1 && r.Year <= g.Year+1
}

// Answers reports whether the name of a release says by itself that it is what somebody looks
// for, whatever its quality is.
func (g Goal) Answers(name string) bool {
	r := Parse(name, g.Series)
	ok := g.Certain(r)
	if g.Series {
		g.part(r, func(string, ...any) { ok = false })
	}
	return ok
}

func (g Goal) named(r Release) bool {
	return slices.ContainsFunc(g.Names, func(n string) bool {
		return naming.Same(n, r.Title) || (r.AltTitle != "" && naming.Same(n, r.AltTitle))
	})
}

// Assess judges one release. byID tells that the indexer itself says which title it
// is.
func (g Goal) Assess(name string, size int64, byID bool) Verdict {
	r := Parse(name, g.Series)
	r.complete(g.Original)
	v := Verdict{Release: r}
	against := func(code string, args ...any) { v.Against = append(v.Against, quality.Note{Code: code, Args: args}) }
	hint := func(code string, args ...any) { v.Hints = append(v.Hints, quality.Note{Code: code, Args: args}) }

	switch {
	case g.named(r):
	case byID:
		hint(NameDiffers, r.Title)
	default:
		against(OtherTitle, r.Title)
	}
	if !g.Series && r.Year > 0 && g.Year > 0 && (r.Year < g.Year-1 || r.Year > g.Year+1) {
		against(OtherYear, r.Year, g.Year)
	}
	if !r.Kind.Main() {
		against(ExtraFile)
	}
	if g.Series {
		g.part(r, against)
	}
	if r.Recorded {
		against(Recorded)
	}
	switch {
	case size <= 0:
		against(NoSize)
	case size < minimum:
		against(TooSmall)
	}
	if r.Multi && !r.Dual {
		hint(SeveralParts)
	}

	for _, s := range r.Tech.Subtitles {
		if !r.speaks(s.Language) && !r.Multi {
			hint(OnlyWritten, s.Language)
		}
	}

	candidate := &domain.File{Size: size, Tech: r.Tech}
	notes := g.Profile.Check(candidate, g.Have)
	if r.Multi {
		// Nobody knows which languages it has, so none of them counts as missing.
		notes = slices.DeleteFunc(notes, func(n quality.Note) bool { return n.Code == quality.NoLanguage || n.Code == quality.LostLanguage })
	}
	v.Against = append(v.Against, notes...)
	if len(g.Have) > 0 {
		g.compare(&v, candidate, against)
	} else if len(notes) == 0 {
		v.For = append(v.For, quality.Note{Code: FitsProfile})
	}
	if least := thin[r.Tech.Height]; g.Minutes > 0 && least > 0 && size > 0 && !r.Pack && size/int64(g.Minutes)*60 < least {
		hint(Compressed)
	}
	v.Fits = len(v.Against) == 0
	return v
}

// part compares the numbers of a release with the wanted part of a series.
func (g Goal) part(r Release, against func(string, ...any)) {
	last := max(r.Season, r.LastSeason)
	switch {
	case g.Scope.All():
		if !r.Pack {
			against(OnlyPart)
		}
	case r.Season < 0 && !r.Pack:
		against(NoEpisode)
	case g.Scope.Season < r.Season || g.Scope.Season > last:
		against(OtherSeason, r.Season)
	case g.Scope.Episode == 0:
		if !r.Pack {
			against(OnlyPart)
		}
	case r.Pack:
		against(WholeSeason)
	case !slices.Contains(r.Episodes, g.Scope.Episode):
		against(OtherEpisode)
	}
}

// compare weighs a release against the files that are there.
func (g Goal) compare(v *Verdict, candidate *domain.File, against func(string, ...any)) {
	r := v.Release
	if slices.ContainsFunc(g.Have, func(f *domain.File) bool { return f.Name.Edition != r.Edition }) {
		against(OtherCut)
	}
	have := g.size()
	if candidate.Size > 0 && have > 0 {
		v.Saved = have - candidate.Size
	}
	v.For = append(v.For, quality.Gains(candidate, g.Have)...)
	better := len(v.For) > 0
	switch g.Purpose {
	case domain.PurposeSmaller:
		switch {
		case candidate.Size <= 0 || have <= 0:
		case v.Saved <= 0:
			against(NotSmaller, -v.Saved)
		case v.Saved*100 < have*int64(g.Profile.MinPercent):
			against(HardlySmall, v.Saved)
		}
	case domain.PurposeBetter:
		if !better {
			against(NotBetter)
		}
	}
	switch {
	case v.Saved > 0:
		v.For = append(v.For, quality.Note{Code: Smaller, Args: []any{v.Saved}})
	case v.Saved < 0:
		v.Hints = append(v.Hints, quality.Note{Code: Larger, Args: []any{-v.Saved}})
	}
}

// Rank orders two judged releases of the same goal, the more useful one first.
func (g Goal) Rank(a, b Verdict, sizeA, sizeB int64) int {
	yes := func(v bool) int {
		if v {
			return 0
		}
		return 1
	}
	if c := cmp.Or(cmp.Compare(yes(a.Fits), yes(b.Fits)), cmp.Compare(len(a.Against), len(b.Against))); c != 0 {
		return c
	}
	if g.Purpose == domain.PurposeSmaller {
		return cmp.Compare(b.Saved, a.Saved)
	}
	compressed := func(v Verdict) int {
		return yes(!slices.ContainsFunc(v.Hints, func(n quality.Note) bool { return n.Code == Compressed }))
	}
	lines := func(v Verdict) int {
		h := v.Release.Tech.Height
		if g.Profile.Height > 0 && h >= g.Profile.Height {
			return g.Profile.Height // more than wanted is not better
		}
		return h
	}
	return cmp.Or(cmp.Compare(lines(b), lines(a)), cmp.Compare(quality.RangeRank(b.Release.Tech), quality.RangeRank(a.Release.Tech)),
		cmp.Compare(compressed(a), compressed(b)), cmp.Compare(sizeA, sizeB))
}
