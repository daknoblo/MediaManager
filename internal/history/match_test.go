package history

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/identify"
	"github.com/daknoblo/MediaManager/internal/importers"
	"github.com/daknoblo/MediaManager/internal/importers/netflix"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// invented is a small world of movies and series. Every title is made up.
type invented struct {
	kind     string
	id       int64
	de, en   string
	original string
	date     string
	votes    int
	seasons  map[int][][2]string // titles of the episodes, German and English
}

func pairs(texts ...string) [][2]string {
	var out [][2]string
	for _, t := range texts {
		de, en, found := strings.Cut(t, "|")
		if !found {
			en = de
		}
		out = append(out, [2]string{de, en})
	}
	return out
}

func numbered(word string, n int) [][2]string {
	var out [][2]string
	for i := range n {
		out = append(out, [2]string{fmt.Sprintf("%s %d", word, i+1), fmt.Sprintf("Episode %d", i+1)})
	}
	return out
}

var world = []invented{
	{kind: "tv", id: 1, de: "Der Möwenturm", en: "Gull Tower", date: "2018-03-01", votes: 900, seasons: map[int][][2]string{
		1: pairs("Ebbe|Low Tide", "Flut|High Tide", "Das Leuchtfeuer|The Beacon", "Nebelhorn|Foghorn"),
		2: pairs("Treibgut|Flotsam", "Die Überfahrt|The Crossing", "Salz|Salt")}},
	{kind: "tv", id: 2, de: "Copper Lake", en: "Copper Lake", date: "2015-01-01", votes: 3000, seasons: map[int][][2]string{
		0: pairs("Das Weihnachtsspecial|The Holiday Special"),
		1: pairs("Der Steg|The Pier", "Kaltes Wasser|Cold Water", "Unter Eis|Below the Ice"),
		2: pairs("Die Fähre|The Ferry", "Kapitel 2: Niedrigwasser|Chapter Two: Low Water", "Staub|Dust"),
		3: pairs("Heimkehr|Homecoming", "Asche|Ash", "Der letzte Damm|The Last Dam")}},
	// Two series share a name; only the episodes tell them apart.
	{kind: "tv", id: 3, de: "Das Büro am Kanal", en: "The Canal Office", date: "2005-01-01", votes: 400, seasons: map[int][][2]string{1: pairs("Die Kopiererin|The Copyist", "Inventur|Stocktaking", "Der Neue|The New One")}},
	{kind: "tv", id: 4, de: "Das Büro am Kanal", en: "The Canal Office", date: "2012-01-01", votes: 600, seasons: map[int][][2]string{1: pairs("Montag|Monday", "Betriebsausflug|Company Outing", "Kündigung|Notice")}},
	{kind: "tv", id: 5, de: "Nachtarchiv", en: "Night Archive", date: "2016-07-01", votes: 9000, seasons: map[int][][2]string{
		3: pairs("Kapitel eins: Staub|Chapter One: Dust", "Kapitel zwei: Asche|Chapter Two: Ash"),
		4: pairs("Kapitel eins: Glut|Chapter One: Ember", "Kapitel zwei: Rauch|Chapter Two: Smoke")}},
	{kind: "tv", id: 6, de: "Das Pendel", en: "The Pendulum", date: "2020-01-01", votes: 200, seasons: map[int][][2]string{1: numbered("Folge", 6)}},
	{kind: "tv", id: 7, de: "Hafenraub", en: "Harbor Heist", original: "Robo en el puerto", date: "2017-01-01", votes: 5000, seasons: map[int][][2]string{1: numbered("Folge", 9), 2: numbered("Folge", 8)}},
	{kind: "tv", id: 8, de: "Marleys Kosmos: Die Verteidiger", en: "Marley's Cosmos: The Defenders", date: "2019-01-01", votes: 700, seasons: map[int][][2]string{1: pairs("Aufbruch|Departure", "Rückkehr|Return")}},
	{kind: "tv", id: 9, de: "Die Uhrmacherin", en: "The Clockmaker", date: "2021-01-01", votes: 40, seasons: map[int][][2]string{1: pairs("Feder|Spring", "Pendel|Pendulum", "Zeiger|Hand")}},
	{kind: "tv", id: 10, de: "Tierreich Nord", en: "Northern Wildlife", date: "2019-01-01", votes: 60, seasons: map[int][][2]string{1: pairs("Eisbären|Polar Bears", "Walrosse|Walruses", "Polarfüchse|Arctic Foxes")}},
	{kind: "tv", id: 11, de: "Quiet", en: "Quiet", date: "2024-05-01", votes: 10, seasons: map[int][][2]string{1: pairs("Eins|One")}},

	{kind: "movie", id: 101, de: "Zug, der nie hält", en: "The Train That Never Stops", date: "2019-01-01", votes: 800},
	{kind: "movie", id: 102, de: "Sternengarten – Teil 2", en: "Star Orchard: Part 2", date: "2021-01-01", votes: 4000},
	{kind: "movie", id: 103, de: "Sternengarten – Teil 1: Die Saat", en: "Star Orchard: Part 1: The Seed", date: "2019-01-01", votes: 5000},
	{kind: "movie", id: 104, de: "Mission: Orchidee – Der Fall", en: "Mission: Orchid – The Fall", date: "2022-01-01", votes: 7000},
	{kind: "movie", id: 105, de: "Quiet", en: "Quiet", date: "2014-01-01", votes: 6000},
	{kind: "movie", id: 106, de: "Quiet", en: "Quiet", date: "2016-01-01", votes: 3},
	{kind: "movie", id: 107, de: "Glashaus", en: "Glasshouse", date: "2001-01-01", votes: 900},
	{kind: "movie", id: 108, de: "Glashaus", en: "Glasshouse", date: "2021-01-01", votes: 700},
	{kind: "movie", id: 109, de: "Kupferne Tage", en: "Copper Days", date: "2010-01-01", votes: 300},
	{kind: "movie", id: 110, de: "Nachtarchiv: Der Film", en: "Night Archive: The Movie", date: "2023-01-01", votes: 200},
	{kind: "movie", id: 111, de: "Rückenwind III", en: "Tailwind III", date: "2011-01-01", votes: 500},
	{kind: "movie", id: 112, de: "Über den Dächern & unter den Brücken", en: "Above Roofs & Below Bridges", date: "2013-01-01", votes: 250},
	{kind: "movie", id: 113, de: "Winterlicht", en: "Winter Light", date: "2025-12-01", votes: 100},
	{kind: "movie", id: 114, de: "Winterlicht", en: "Winter Light", date: "2003-01-01", votes: 20},
}

// tmdbIn answers like TMDB would in one language.
type tmdbIn struct {
	language string
	requests *int
}

func (c tmdbIn) name(v invented) string {
	if c.language == "de" {
		return v.de
	}
	return v.en
}

func (c tmdbIn) SearchTitles(_ context.Context, kind, query string) ([]tmdb.MediaResult, error) {
	*c.requests++
	words := strings.Fields(identify.Normalize(query))
	var out []tmdb.MediaResult
	for _, v := range world {
		if (kind == media.Series) != (v.kind == "tv") {
			continue
		}
		text := identify.Normalize(v.de + " " + v.en + " " + v.original)
		hits := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				hits++
			}
		}
		if len(words) == 0 || hits*2 < len(words) {
			continue
		}
		r := tmdb.MediaResult{ID: v.id, VoteCount: v.votes}
		if v.kind == "tv" {
			r.Name, r.OriginalName, r.FirstAirDate = c.name(v), v.original, v.date
		} else {
			r.Title, r.OriginalTitle, r.ReleaseDate = c.name(v), v.original, v.date
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b tmdb.MediaResult) int { return b.VoteCount - a.VoteCount })
	return out, nil
}

func (c tmdbIn) find(id int64) (invented, bool) {
	for _, v := range world {
		if v.kind == "tv" && v.id == id {
			return v, true
		}
	}
	return invented{}, false
}

func (c tmdbIn) TV(_ context.Context, id int64) (tmdb.TVShow, error) {
	*c.requests++
	v, ok := c.find(id)
	if !ok {
		return tmdb.TVShow{}, tmdb.ErrNotFound
	}
	show := tmdb.TVShow{ID: id, Name: c.name(v)}
	for n, episodes := range v.seasons {
		show.Seasons = append(show.Seasons, tmdb.SeasonSummary{SeasonNumber: n, EpisodeCount: len(episodes)})
	}
	return show, nil
}

func (c tmdbIn) Season(_ context.Context, id int64, number int) (tmdb.Season, error) {
	*c.requests++
	v, _ := c.find(id)
	episodes, ok := v.seasons[number]
	if !ok {
		return tmdb.Season{}, tmdb.ErrNotFound
	}
	out := tmdb.Season{SeasonNumber: number}
	for i, names := range episodes {
		e := tmdb.Episode{SeasonNumber: number, EpisodeNumber: i + 1, Name: names[1]}
		if c.language == "de" {
			e.Name = names[0]
		}
		out.Episodes = append(out.Episodes, e)
	}
	return out, nil
}

// sample lists lines with what they stand for: title and, for series, episode.
// "?" expects the review, "S2" a season without a known episode.
const sample = `
Der Möwenturm: Staffel 1: Ebbe | tv/1 1x1
Der Möwenturm: Staffel 1: Flut | tv/1 1x2
Der Möwenturm: Staffel 1: Das Leuchtfeuer | tv/1 1x3
Der Möwenturm: Staffel 1: Nebelhorn | tv/1 1x4
Der Möwenturm: Staffel 2: Treibgut | tv/1 2x1
Der Möwenturm: Staffel 2: Die Ueberfahrt | tv/1 2x2
Der Möwenturm: Staffel 2: Salz | tv/1 2x3
Copper Lake: Staffel 1: Der Steg | tv/2 1x1
Copper Lake: Staffel 1: Kaltes Wasser | tv/2 1x2
Copper Lake: Staffel 1: Unter Eis | tv/2 1x3
Copper Lake: Staffel 2: Die Fähre | tv/2 2x1
Copper Lake: Staffel 2: Kapitel 2: Niedrigwasser | tv/2 2x2
Copper Lake: Staffel 2: Staub | tv/2 2x3
Copper Lake: Staffel 4: Heimkehr | tv/2 3x1
Copper Lake: Staffel 4: Asche | tv/2 3x2
Copper Lake: Staffel 3: Ein Titel, den niemand kennt | tv/2 S3
Copper Lake: Das Weihnachtsspecial | tv/2 0x1
Das Büro am Kanal: Staffel 1: Montag | tv/4 1x1
Das Büro am Kanal: Staffel 1: Betriebsausflug | tv/4 1x2
Das Büro am Kanal: Staffel 1: Kündigung | tv/4 1x3
Nachtarchiv: Nachtarchiv 3: Kapitel eins: Staub | tv/5 3x1
Nachtarchiv: Nachtarchiv 3: Kapitel zwei: Asche | tv/5 3x2
Nachtarchiv: Nachtarchiv 4: Kapitel eins: Glut | tv/5 4x1
Nachtarchiv: Nachtarchiv 4: Kapitel zwei: Rauch | tv/5 4x2
Nachtarchiv: Der Film | movie/110
Das Pendel: Miniserie: Folge 1 | tv/6 1x1
Das Pendel: Miniserie: Folge 2 | tv/6 1x2
Das Pendel: Miniserie: Folge 6 | tv/6 1x6
Hafenraub: Teil 1: Folge 1 | tv/7 1x1
Hafenraub: Teil 1: Folge 2 | tv/7 1x2
Hafenraub: Teil 2: Folge 8 | tv/7 2x8
Hafenraub: Teil 2: Folge 1 | tv/7 2x1
Marleys Kosmos: Die Verteidiger: Staffel 1: Aufbruch | tv/8 1x1
Marleys Kosmos: Die Verteidiger: Staffel 1: Rückkehr | tv/8 1x2
Die Uhrmacherin: Feder | tv/9 1x1
Die Uhrmacherin: Pendel | tv/9 1x2
Die Uhrmacherin: Eine Folge mit anderem Namen | tv/9
Tierreich Nord: Eisbären | tv/10 1x1
Tierreich Nord: Walrosse | tv/10 1x2
Tierreich Nord: Polarfüchse | tv/10 1x3
Zug, der nie hält | movie/101
Sternengarten: Teil 2 | movie/102
Sternengarten: Teil 1: Die Saat | movie/103
Mission: Orchidee – Der Fall | movie/104
Quiet | movie/105
Glashaus | ?
Kupferne Tage | movie/109
Rückenwind 3 | movie/111
Über den Dächern und unter den Brücken | movie/112
Winterlicht | movie/114
Glashaus (2021) | movie/108
Ein Film, den es nicht gibt | ?
Kupferne Nächte | ?
`

const englishSample = `
Gull Tower: Season 1: Low Tide | tv/1 1x1
Gull Tower: Season 1: High Tide | tv/1 1x2
Gull Tower: Season 1: The Beacon | tv/1 1x3
Gull Tower: Season 1: Foghorn | tv/1 1x4
Gull Tower: Season 2: Flotsam | tv/1 2x1
Gull Tower: Season 2: The Crossing | tv/1 2x2
Gull Tower: Season 2: Salt | tv/1 2x3
Copper Lake: Season 1: The Pier | tv/2 1x1
Copper Lake: Season 1: Cold Water | tv/2 1x2
Copper Lake: Season 2: Chapter Two: Low Water | tv/2 2x2
Copper Lake: Season 3: The Last Dam | tv/2 3x3
The Canal Office: Season 1: Monday | tv/4 1x1
The Canal Office: Season 1: Notice | tv/4 1x3
Night Archive: Night Archive 3: Chapter One: Dust | tv/5 3x1
Night Archive: Night Archive 4: Chapter Two: Smoke | tv/5 4x2
The Pendulum: Limited Series: Episode 1 | tv/6 1x1
The Pendulum: Limited Series: Episode 2 | tv/6 1x2
The Pendulum: Limited Series: Episode 3 | tv/6 1x3
The Pendulum: Limited Series: Episode 4 | tv/6 1x4
The Pendulum: Limited Series: Episode 5 | tv/6 1x5
The Pendulum: Limited Series: Episode 6 | tv/6 1x6
Harbor Heist: Part 1: Episode 1 | tv/7 1x1
Harbor Heist: Part 1: Episode 2 | tv/7 1x2
Harbor Heist: Part 1: Episode 3 | tv/7 1x3
Harbor Heist: Part 1: Episode 4 | tv/7 1x4
Harbor Heist: Part 1: Episode 5 | tv/7 1x5
Harbor Heist: Part 1: Episode 6 | tv/7 1x6
Harbor Heist: Part 1: Episode 7 | tv/7 1x7
Harbor Heist: Part 1: Episode 8 | tv/7 1x8
Harbor Heist: Part 1: Episode 9 | tv/7 1x9
Harbor Heist: Part 2: Episode 1 | tv/7 2x1
Harbor Heist: Part 2: Episode 2 | tv/7 2x2
Harbor Heist: Part 2: Episode 3 | tv/7 2x3
Harbor Heist: Part 2: Episode 4 | tv/7 2x4
Harbor Heist: Part 2: Episode 5 | tv/7 2x5
Harbor Heist: Part 2: Episode 6 | tv/7 2x6
Harbor Heist: Part 2: Episode 7 | tv/7 2x7
Harbor Heist: Part 2: Episode 8 | tv/7 2x8
Marley's Cosmos: The Defenders: Season 1: Departure | tv/8 1x1
The Clockmaker: Spring | tv/9 1x1
The Clockmaker: Hand | tv/9 1x3
Northern Wildlife: Polar Bears | tv/10 1x1
Northern Wildlife: Walruses | tv/10 1x2
The Train That Never Stops | movie/101
Star Orchard: Part 2 | movie/102
Mission: Orchid – The Fall | movie/104
Copper Days | movie/109
Tailwind III | movie/111
Above Roofs and Below Bridges | movie/112
Glasshouse | ?
A Film Nobody Made | ?
`

// Of what is matched without asking, at least 95 % has to be right.
func TestInventedSampleIsRecognized(t *testing.T) {
	automatic, right, lines := 0, 0, 0
	for name, text := range map[string]string{"German": sample, "English": englishSample} {
		t.Run(name, func(t *testing.T) {
			a, r, l := recognize(t, text)
			automatic, right, lines = automatic+a, right+r, lines+l
		})
	}
	t.Logf("%d of %d lines matched automatically, %d of them right", automatic, lines, right)
	if lines < 100 || right*100 < automatic*95 || automatic*100 < lines*90 {
		t.Errorf("%d lines, %d automatic, %d right", lines, automatic, right)
	}
}

func recognize(t *testing.T, sample string) (automatic, right, lines int) {
	t.Helper()
	want := map[string]string{}
	file := "Title,Date\n"
	for i, l := range strings.Split(strings.TrimSpace(sample), "\n") {
		title, target, _ := strings.Cut(l, " | ")
		want[title] = target
		file += fmt.Sprintf("%q,%d.3.24\n", title, 28-i%27)
		lines++
	}
	importer := netflix.Importer{}
	result, err := importer.Parse([]byte(file), importers.Options{})
	if err != nil || len(result.Records) != lines {
		t.Fatalf("%d records of %d, %v", len(result.Records), lines, err)
	}
	requests := 0
	m := newMatcher([]catalog{tmdbIn{"de", &requests}, tmdbIn{"en", &requests}})
	names, rows := arrange(netflix.Source, result.Records)
	clusters := map[string][]name{}
	var order []string
	for i := range names {
		names[i].ID, names[i].State = int64(i+1), domain.MatchNew
		n := name{ImportTitle: names[i]}
		for j := range rows {
			if rows[j].Key == n.Key {
				rows[j].ID = int64(j + 1)
				n.rows = append(n.rows, rows[j])
				n.Last = max(n.Last, rows[j].Date)
				if n.First == "" || rows[j].Date < n.First {
					n.First = rows[j].Date
				}
			}
		}
		if clusters[n.Cluster] == nil {
			order = append(order, n.Cluster)
		}
		clusters[n.Cluster] = append(clusters[n.Cluster], n)
	}
	for _, c := range order {
		matches, err := m.cluster(t.Context(), clusters[c])
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range clusters[c] {
			match := matches[n.ID]
			for _, r := range n.rows {
				got := describe(match, r.ID)
				if match.State == domain.MatchFound {
					automatic++
				}
				if got == want[r.Title] {
					if match.State == domain.MatchFound {
						right++
					}
					continue
				}
				t.Errorf("%s: %s, want %s (%.2f, %+v)", r.Title, got, want[r.Title], match.Confidence, match.Candidates)
			}
		}
	}
	return automatic, right, lines
}

func describe(m store.Match, row int64) string {
	if m.State != domain.MatchFound {
		return "?"
	}
	if m.Title.Kind == media.MediaMovie {
		return fmt.Sprintf("movie/%d", m.Title.TMDBID)
	}
	out := fmt.Sprintf("tv/%d", m.Title.TMDBID)
	switch e, known := m.Episodes[row]; {
	case known && e.Number > 0:
		out += fmt.Sprintf(" %dx%d", e.Season, e.Number)
	case known && e.Season > 0:
		out += fmt.Sprintf(" S%d", e.Season)
	}
	return out
}

func TestReviewOffersCandidates(t *testing.T) {
	requests := 0
	m := newMatcher([]catalog{tmdbIn{"de", &requests}})
	for title, want := range map[string][]int64{"Glashaus": {107, 108}, "Kupferne Nächte": {109}} {
		n := name{ImportTitle: store.ImportTitle{ID: 1, Name: title, First: "2024-01-01", Last: "2024-01-01"}, rows: []store.ImportRow{{ID: 1, Title: title}}}
		matches, err := m.cluster(t.Context(), []name{n})
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, c := range matches[1].Candidates {
			got = append(got, c.TMDBID)
		}
		slices.Sort(got)
		if matches[1].State != domain.MatchReview || !slices.Equal(got, want) {
			t.Errorf("%s: %+v", title, matches[1])
		}
	}
	// A name that is only similar is offered; a doubtful one is not preselected.
	for title, want := range map[string]bool{"Der Möwentum: Ein unbekannter Abend": true, "Kupferne Nächte": false} {
		n := name{ImportTitle: store.ImportTitle{ID: 1, Name: title, First: "2024-01-01", Last: "2024-01-01"}, rows: []store.ImportRow{{ID: 1, Title: title}}}
		matches, err := m.cluster(t.Context(), []name{n})
		if err != nil {
			t.Fatal(err)
		}
		g := Group{Names: []store.ImportTitle{{Candidates: matches[1].Candidates}}}
		g.complete()
		if _, ok := g.Likely(); ok != want || len(g.Candidates) == 0 {
			t.Errorf("%s: preselected %v, %+v", title, ok, g.Candidates)
		}
	}
}

// Even a single line tells the season if its part repeats the name.
func TestSingleLineWithRepeatedName(t *testing.T) {
	requests := 0
	m := newMatcher([]catalog{tmdbIn{"de", &requests}})
	title := "Nachtarchiv: Nachtarchiv 4: Kapitel eins: Glut"
	matches, err := m.cluster(t.Context(), []name{{ImportTitle: store.ImportTitle{ID: 1, Name: title, First: "2024-01-01", Last: "2024-01-01"}, rows: []store.ImportRow{{ID: 1, Title: title}}}})
	if err != nil || matches[1].State != domain.MatchFound || matches[1].Title.TMDBID != 5 || matches[1].Episodes[1] != (store.EpisodeRef{Season: 4, Number: 1}) {
		t.Fatalf("%+v, %v", matches[1], err)
	}
}
