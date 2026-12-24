// Package releases reads what the name of a release says about it and judges with
// the quality profile whether it is worth loading. Names are chosen by strangers and
// often incomplete: what a name does not say counts as not known.
package releases

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/naming"
)

// Release is what a name says.
type Release struct {
	domain.FileName
	Tech domain.Technical
	// LastSeason is set for packs with several seasons.
	LastSeason int
	Pack       bool // a whole season or more
	Dual       bool // has the original language as well
	Multi      bool // has several languages without naming them
	Recorded   bool // filmed in a cinema or another early copy
	Subtitled  bool // has subtitles, those of known languages are in Tech
}

func rx(s string) *regexp.Regexp { return regexp.MustCompile(`(?i)` + s) }

const (
	edge = `(?:^|[^\pL\pN])`
	stop = `(?:$|[^\pL\pN])`
)

var (
	seasonPack = rx(edge + `(?:s([0-9]{1,3})(?:\s*-?\s*s?([0-9]{1,3}))?|(?:staffel|season|series)[\s._-]*([0-9]{1,3})(?:\s*-\s*([0-9]{1,3}))?)` + stop)
	anyEpisode = rx(edge + `s[0-9]{1,3}[\s._-]*e[0-9]{1,4}`)
	password   = regexp.MustCompile(`^(.*?)\s*\{\{(.*)\}\}\s*$`)

	heights = []struct {
		pattern *regexp.Regexp
		lines   int
	}{
		{rx(edge + `(?:2160[pi]|4k|uhd)` + stop), 2160}, {rx(edge + `(?:1440p|qhd)` + stop), 1440}, {rx(edge + `(?:1080[pi]|fhd)` + stop), 1080},
		{rx(edge + `720p` + stop), 720}, {rx(edge + `576[pi]` + stop), 576}, {rx(edge + `(?:480[pi]|sd)` + stop), 480},
	}
	codecs = []struct {
		pattern *regexp.Regexp
		code    string
	}{
		{rx(edge + `av1` + stop), "av1"}, {rx(edge + `(?:[xh][\s.]?265|hevc)` + stop), "hevc"}, {rx(edge + `(?:[xh][\s.]?264|avc)` + stop), "h264"},
		{rx(edge + `(?:xvid|divx)` + stop), "mpeg4"}, {rx(edge + `mpeg-?2` + stop), "mpeg2video"},
	}
	ranges = []struct {
		pattern *regexp.Regexp
		code    string
	}{
		{rx(edge + `(?:dv|dovi|dolby[\s.]?vision)` + stop), domain.RangeDV}, {rx(edge + `(?:hdr(?:10)?(?:\+|plus|p)?|pq)` + stop), domain.RangePQ},
		{rx(edge + `hlg` + stop), domain.RangeHLG}, {rx(edge + `sdr` + stop), domain.RangeSDR},
	}
	languages = []struct {
		pattern *regexp.Regexp
		code    string
	}{
		{rx(edge + `(?:german|deutsch|ger|deu)` + stop), "de"}, {rx(edge + `(?:english|englisch|eng)` + stop), "en"},
		{rx(edge + `(?:french|truefrench|vff|vfq|fra|fre)` + stop), "fr"}, {rx(edge + `(?:italian|ita)` + stop), "it"},
		{rx(edge + `(?:spanish|castellano|spa|esp)` + stop), "es"}, {rx(edge + `(?:dutch|flemish|nld)` + stop), "nl"},
		{rx(edge + `(?:japanese|jpn|jap)` + stop), "ja"}, {rx(edge + `(?:korean|kor)` + stop), "ko"}, {rx(edge + `(?:polish|pol)` + stop), "pl"},
		{rx(edge + `(?:portuguese|por)` + stop), "pt"}, {rx(edge + `(?:russian|rus)` + stop), "ru"}, {rx(edge + `(?:turkish|tur)` + stop), "tr"},
		{rx(edge + `(?:swedish|swe)` + stop), "sv"}, {rx(edge + `(?:danish|dan)` + stop), "da"}, {rx(edge + `(?:norwegian|nor)` + stop), "no"},
		{rx(edge + `(?:finnish|fin)` + stop), "fi"}, {rx(edge + `(?:czech|cze)` + stop), "cs"}, {rx(edge + `(?:hungarian|hun)` + stop), "hu"},
		{rx(edge + `(?:chinese|mandarin|chi)` + stop), "zh"}, {rx(edge + `hindi` + stop), "hi"},
	}
	dual     = rx(edge + `(?:dl|dual)` + stop)
	webDL    = rx(`web[\s._-]?dl`)
	multi    = rx(edge + `(?:ml|multi)` + stop)
	recorded = rx(edge + `(?:(?:hd)?cam(?:rip)?|(?:hd)?ts(?:rip)?|telesync|(?:hd)?tc(?:rip)?|telecine|(?:dvd|bd|web)?scr(?:eener)?|screener|workprint|pdtv\.cam)` + stop)
	disc     = rx(edge + `dvd(?:[\s-]?(?:rip|r|5|9))?` + stop)
)

// Password splits a name of the form "Name{{password}}".
func Password(name string) (clean, secret string) {
	if m := password.FindStringSubmatch(name); m != nil {
		return m[1], m[2]
	}
	return name, ""
}

// Parse reads the name of a release of a movie or a series.
func Parse(name string, series bool) Release {
	name, _ = Password(strings.TrimSpace(name))
	name = strings.NewReplacer("/", " ", "\\", " ").Replace(name)
	role := domain.RoleMovies
	if series {
		role = domain.RoleSeries
	}
	var out Release
	pack := seasonPack.FindStringSubmatchIndex(name)
	if series && pack != nil && !anyEpisode.MatchString(name) {
		out.FileName = domain.FileName{Kind: domain.FileEpisode, Edition: naming.Edition(name), Season: -1}
		out.Title, out.Year = naming.Title(name[:pack[0]])
		group := func(i int) int {
			if pack[2*i] < 0 {
				return -1
			}
			n, _ := strconv.Atoi(name[pack[2*i]:pack[2*i+1]])
			return n
		}
		out.Season = max(group(1), group(3))
		if last := max(group(2), group(4)); last > out.Season {
			out.LastSeason = last
		}
		out.Pack = true
	} else {
		// The reading of file names needs an extension to leave out.
		out.FileName = naming.Parse(role, name+".mkv")
	}
	out.describe(details(name, out.FileName))
	return out
}

// details returns the part of a name behind the title: "Dual" and "4K" can belong to
// the title just as well.
func details(name string, parsed domain.FileName) string {
	at := 0
	for _, word := range strings.FieldsFunc(parsed.Title, func(r rune) bool { return strings.ContainsRune(" ._-", r) }) {
		i := strings.Index(strings.ToLower(name[at:]), strings.ToLower(word))
		if i < 0 {
			break
		}
		at += i + len(word)
	}
	return name[at:]
}

func (r *Release) describe(text string) {
	for _, h := range heights {
		if h.pattern.MatchString(text) {
			r.Tech.Height = h.lines
			break
		}
	}
	if r.Tech.Height == 0 && disc.MatchString(text) {
		r.Tech.Height = 576
	}
	for _, c := range codecs {
		if c.pattern.MatchString(text) {
			r.Tech.Codec = c.code
			break
		}
	}
	for _, v := range ranges {
		if v.pattern.MatchString(text) {
			r.Tech.Range = v.code
			break
		}
	}
	text, subs, subtitled := written(text)
	r.Tech.Subtitles, r.Subtitled = tracks(subs), subtitled
	for _, l := range languages {
		if l.pattern.MatchString(text) {
			r.Tech.Audio = append(r.Tech.Audio, domain.Track{Language: l.code})
		}
	}
	plain := webDL.ReplaceAllString(text, " ") // "WEB-DL" has nothing to do with languages
	r.Dual, r.Multi = dual.MatchString(plain), multi.MatchString(plain)
	r.Recorded = recorded.MatchString(text)
}

func (r *Release) speaks(language string) bool {
	return slices.ContainsFunc(r.Tech.Audio, func(t domain.Track) bool { return t.Language == language })
}

// complete adds what follows from the original language of the title: a release that
// names no language usually has the original one, and "DL" adds it.
func (r *Release) complete(original string) {
	if original != "" && !r.speaks(original) && (r.Dual || (len(r.Tech.Audio) == 0 && !r.Multi)) {
		r.Tech.Audio = append(r.Tech.Audio, domain.Track{Language: original})
	}
}
