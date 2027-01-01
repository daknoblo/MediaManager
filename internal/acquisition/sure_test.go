package acquisition

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// What an independent review has found: releases that looked like the title because of a term,
// terms and searches that showed to others, and real names nobody asked for any more.

func textIndexer() *fakes.Indexer { return &fakes.Indexer{ID: 1, Name: "One", QueryLimit: 1000} }

// offers answers questions for some words with a release, and all others with nothing.
func (f *fixture) offers(words, not, release string) {
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if text := q.Get("query"); strings.Contains(text, words) && (not == "" || !strings.Contains(text, not)) {
			return []fakes.Offer{{Name: release, Size: 5e9}}
		}
		return nil
	}
}

func (f *fixture) remember(kind string, id int64, term string) {
	f.t.Helper()
	if err := f.st.SetSearchTerm(f.t.Context(), kind, id, false, term, 0); err != nil {
		f.t.Fatal(err)
	}
}

func TestOnlyWhatIsCertainFits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ask       SearchRequest
		not       string
		release   string
		fits      int
		published gap
	}{
		"a name several movies have": {SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Term: "Glasshouse"}, "2015", "Glasshouse.German.1080p.WEB.x264-REMAKE", 0, oldMovie},
		"a series of another year":   {SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}, Term: "Neon Harbour 1978"}, "", "Neon.Harbour.1978.S01.1080p.WEB.x264-OLD", 0, wholeOne},
		"a series of the same year":  {SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}, Term: "Neon Harbour German"}, "", "Neon.Harbour.S01.1080p.WEB.x264-GRP", 1, wholeOne},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, textIndexer())
			f.offers(c.ask.Term, c.not, c.release)
			c.ask.Keep = true
			if r := f.search(f.loader, c.ask); r.Fitting != c.fits || len(r.Offers) != 1 || Doubtful(r.Offers[0].Against) != (c.fits == 0) {
				t.Errorf("%d fit: %+v", r.Fitting, r.Offers)
			}
			f.publish(c.published)
			f.gapsDaily(5)
			f.pass(time.Hour)
			f.pass(61 * surveyDay)
			if got := f.results(); len(got) != c.fits {
				t.Errorf("%d wait for a decision: %q", len(got), f.asks())
			}
		})
	}
	// The same for a title TMDB does not know.
	f := newFixture(t, textIndexer())
	f.offers("Night", "", "Night.Watch.2021.S01.1080p.WEB.x264-GRP")
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaSeries, Name: "Night Watch", Year: 1998}, false)
	if err != nil {
		t.Fatal(err)
	}
	f.ownFile("docs", false, "Night Watch/a.mkv", own)
	if r := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: own.TMDBID, Scope: domain.Scope{Season: 1}}); r.Fitting != 0 || len(r.Offers) != 1 {
		t.Errorf("%+v", r.Offers)
	}
}

// The scheduled check does not take another series for a smaller version.
func TestTheSurveyIsNotFooledByATerm(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	for _, e := range []string{"E01", "E02"} {
		f.file("series", domain.RoleSeries, false, "Neonhafen/Season 01/Neonhafen S01"+e+".mkv", media.MediaSeries, 1, 9, 720, "de")
	}
	f.offers("1978", "", "Neon.Harbour.1978.S01.German.1080p.WEB.x265-OLD")
	f.remember(media.MediaSeries, 1, "Neon Harbour 1978")
	f.surveyDaily(5)
	for range 4 {
		f.tick(31 * 24 * time.Hour)
	}
	asked := strings.Join(f.asks(), "|")
	if !strings.Contains(asked, "1978") || !strings.Contains(asked, "Neonhafen S01") {
		t.Errorf("it does not ask for both in turn: %q", f.asks())
	}
	if got := f.found(); len(got.List) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestDoubtfulReleasesNeedAnAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	f.offers("Different", "", "Completely.Different.1999.1080p.WEB.x264-GRP")
	program := agent(f.admin, f.admin.UserID, domain.LibraryView, domain.Download)
	for _, who := range []domain.Actor{program, f.loader} {
		r := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Term: "Different"})
		if receipt, err := f.Confirm(t.Context(), who, r.Offers[0].ID, true, false); !errors.Is(err, ErrUnsure) || receipt.Download != 0 || f.sab.Adds != 0 {
			t.Errorf("%s: %+v, %v", who.Type, receipt, err)
		}
	}
}

// The real names are still asked for, and a term costs nobody who waits for a wish more.
func TestATermDoesNotReplaceTheNames(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	f.offers("Neon", "Port", "Neon.Harbour.S01.1080p.WEB.x264-GRP")
	f.remember(media.MediaSeries, 1, "Port of Neon")
	f.publish(wholeOne)
	f.gapsDaily(5)
	f.pass(time.Hour)
	if len(f.results()) != 1 {
		t.Errorf("what is offered under its real name is not found: %q", f.asks())
	}

	f = newFixture(t, textIndexer())
	f.remember(media.MediaSeries, 1, "Port of Neon")
	f.publish(gap{kind: media.MediaSeries, id: 1, season: 0, episodes: []int{1, 2}, total: 2, date: "2015-04-01"})
	f.gapsDaily(5)
	for range 8 {
		f.pass(61 * surveyDay)
	}
	for _, want := range []string{"search Neonhafen S00E01", "search Neonhafen S00E02", "search Port of Neon S00E01", "search Port of Neon S00E02"} {
		if !slices.Contains(f.asks(), want) {
			t.Errorf("%s is missing in %q", want, f.asks())
		}
	}

	wish := func(term string) (*fixture, int) {
		ix := textIndexer()
		f := newFixture(t, ix)
		if term != "" {
			f.remember(media.MediaMovie, 100, term)
		}
		f.approve(media.MediaMovie, 100)
		f.runSearch(1)
		return f, ix.Queries
	}
	_, before := wish("")
	f, after := wish("Other Words")
	if after != before || !slices.Equal(f.asks()[:1], []string{"search Other Words"}) {
		t.Errorf("%d requests instead of %d: %q", after, before, f.asks())
	}
}

func (f *fixture) approve(kind string, id int64) {
	f.t.Helper()
	if err := f.wish.Create(f.t.Context(), f.wisher, kind, id, 0, ""); err != nil {
		f.t.Fatal(err)
	}
	list, err := f.wish.Requests(f.t.Context(), f.admin, domain.WishOpen)
	if err != nil || len(list) != 1 {
		f.t.Fatal(list, err)
	}
	if err := f.wish.Decide(f.t.Context(), f.admin, list[0].First().ID, true, "", false); err != nil {
		f.t.Fatal(err)
	}
}

// reads returns everything a person can read about searches.
func (f *fixture) reads(who domain.Actor, kind string, id int64) string {
	f.t.Helper()
	term, err := f.Remembered(f.t.Context(), who, kind, id)
	if err != nil {
		f.t.Fatal(err)
	}
	list, err := f.SearchList(f.t.Context(), who, 50)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, q := range list {
		term += "|" + q.Term + "|" + strings.Join(q.Asked, "|")
	}
	return term
}

func TestAWishDoesNotTellAConcealedTerm(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 720, "de")
	r := f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Term: "Secret Words", Keep: true})
	f.approve(media.MediaMovie, 2)
	again := f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Purpose: r.Purpose, Term: r.Terms.Current, Keep: true, Again: true})
	if !again.Concealed || again.Origin == domain.OriginWish {
		t.Errorf("%+v", again.Search)
	}
	if got := f.reads(f.loader, media.MediaMovie, 2); strings.Contains(got, "Secret") {
		t.Errorf("others read %q", got)
	}
}

// Connecting a title TMDB does not know shows nobody what was done while it was hidden.
func TestConnectingKeepsWhatIsHidden(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{true, false} {
		f := newFixture(t, textIndexer())
		own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices", Year: 1998}, false)
		if err != nil {
			t.Fatal(err)
		}
		f.ownFile("docs", false, "Harbour Voices/voices.mkv", own)
		f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 30, 1080, "de")
		f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: own.TMDBID, Term: "Stimmen im Hafen", Keep: true})
		if hidden {
			folders, err := f.st.Folders(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range folders {
				if d.Path == "docs" {
					if err := f.st.UpdateFolder(t.Context(), d.ID, d.Role, true); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if err := f.st.LinkOwnTitle(t.Context(), own.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "Glasshouse"}); err != nil {
			t.Fatal(err)
		}
		if err := f.files.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := f.reads(f.loader, media.MediaMovie, 1); strings.Contains(got, "Stimmen") == hidden {
			t.Errorf("hidden %v: others read %q", hidden, got)
		}
	}
}

// A term for administrators is not in use any more once everybody can see the title.
func TestAConcealedTermEndsWithTheSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	file := f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 720, "de")
	f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Purpose: domain.PurposeBetter, Term: "Secret Words", Keep: true})
	f.file("movies", domain.RoleMovies, false, "Concealed (2015) b.mkv", media.MediaMovie, 2, 20, 720, "de")
	f.prow.Set(func() { f.prow.Searches = nil })
	f.search(f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Purpose: domain.PurposeBetter, File: file, Again: true})
	if got := strings.Join(f.asks(), "|"); strings.Contains(got, "Secret") {
		t.Errorf("nobody sees it, but it is asked for: %s", got)
	}
	if err := f.ForgetTerm(t.Context(), f.admin, media.MediaMovie, 2); err != nil {
		t.Fatal(err)
	}
	if term, err := f.st.SearchTerm(t.Context(), media.MediaMovie, 2, true); err != nil || term != "" {
		t.Errorf("%q, %v", term, err)
	}
}

// Some titles have words that look like the number of a season.
func TestNumbersInTitlesAreNoSeasons(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Season 25 Behind the Scenes", "Studio E24", "S4 Stories", "Code S1"} {
		title := media.Title{Kind: media.MediaSeries, Name: name}
		for _, term := range []string{"", name + " German"} {
			r := searchRun{title: title, names: []string{name}, term: term, search: store.Search{Scope: domain.Scope{Season: 2, Episode: 3}}}
			if q := r.questions(); !strings.HasSuffix(q[0].text, " S02E03") {
				t.Errorf("%q", q[0].text)
			}
		}
		if hasNumber(name+" German", name) || !hasNumber(name+" S02", name) {
			t.Errorf("%s: what somebody has added is not recognized", name)
		}
	}
}

func TestNumbersBesideTheTitleAreFound(t *testing.T) {
	t.Parallel()
	for name, terms := range map[string][]string{"24": {"24 S01E24", "24 S24", "Twenty Four S01E24"}, "S": {"S S01"}, "1883": {"1883 S01", "S01 1883"}} {
		for _, term := range terms {
			if !hasNumber(term, name) {
				t.Errorf("%s: %q", name, term)
			}
		}
	}
}

// What was found stays as long as it is offered, although the questions change.
func TestTurnsDoNotLoseResults(t *testing.T) {
	t.Parallel()
	byNumber := func(name string) func(url.Values) []fakes.Offer {
		return func(q url.Values) []fakes.Offer {
			if strings.Contains(q.Get("query"), "{") {
				return []fakes.Offer{{Name: name, Size: 3e9}}
			}
			return nil
		}
	}
	f := newFixture(t, surveyIndexer())
	f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 30, 1080, "de", "en")
	f.prow.Answer = byNumber("Glasshouse.2015.German.DL.1080p.WEB.x265-GRP")
	f.remember(media.MediaMovie, 1, "House of Glass")
	f.surveyDaily(5)
	for i := range 4 {
		if f.tick(31 * surveyDay); len(f.found().List) != 1 {
			t.Errorf("check %d: %q", i+1, f.asks())
		}
	}
	f.prow.Answer = nil
	f.tick(31 * surveyDay)
	f.tick(31 * surveyDay)
	if got := f.asks(); len(f.found().List) != 0 || !strings.Contains(got[len(got)-1], "House of Glass") {
		t.Errorf("once it is gone, it is the turn of the term: %q", got)
	}

	f = newFixture(t, surveyIndexer())
	f.prow.Answer = byNumber("Neon.Harbour.S01.1080p.WEB.x264-GRP")
	f.remember(media.MediaSeries, 1, "Port of Neon")
	f.publish(wholeOne)
	f.gapsDaily(5)
	for day := range 100 {
		if f.pass(surveyDay); len(f.results()) != 1 {
			t.Fatalf("day %d: nothing to choose, asked %q", day+1, f.asks())
		}
	}
}

// One episode that was found in one way does not keep the others from being found in the other.
func TestOneResultDoesNotDecideForTheOthers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if strings.Contains(q.Get("query"), "{tvdbid") {
			return []fakes.Offer{{Name: "Neon.Harbour.S01E01.1080p.WEB.x265-GRP", Size: 2e9}}
		}
		return []fakes.Offer{{Name: "Neon.Harbour.S01E02.1080p.WEB.x265-GRP", Size: 2e9}, {Name: "Neon.Harbour.S01E03.1080p.WEB.x265-GRP", Size: 2e9}}
	}
	f.remember(media.MediaSeries, 1, "Port of Neon")
	f.publish(gap{kind: media.MediaSeries, id: 1, season: 1, episodes: []int{1, 2, 3}, total: 4, date: "2015-04-01"})
	f.gapsDaily(5)
	seen := map[int]bool{}
	for range 100 {
		f.pass(surveyDay)
		for _, r := range f.results() {
			seen[r.Scope.Episode] = true
		}
	}
	if len(seen) != 3 {
		t.Errorf("only %v were offered: %q", seen, f.asks())
	}
}

// Another season of the title is no answer, so the real name is asked for as well.
func TestAnotherSeasonIsNoAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if strings.Contains(q.Get("query"), "Port") {
			return []fakes.Offer{{Name: "Neon.Harbour.S02.1080p.WEB.x264-GRP", Size: 3e9}}
		}
		return []fakes.Offer{{Name: "Neon.Harbour.S02.1080p.WEB.x264-GRP", Size: 3e9}, {Name: "Neon.Harbour.S01.1080p.WEB.x264-GRP", Size: 3e9}}
	}
	f.remember(media.MediaSeries, 1, "Port of Neon")
	r := f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}})
	if r.Fitting != 1 || len(r.Offers) != 2 || r.Report[0].Found != 2 {
		t.Errorf("%q, %d fit, %+v", f.asks(), r.Fitting, r.Report)
	}
}

// What was looked for before the title was connected stays uncertain when it is loaded later.
func TestLoadingAfterConnectingIsUnsure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, textIndexer())
	f.offers("Harbour", "", "Harbour.Voices.2015.1080p.WEB.x264-GRP")
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices", Year: 2015}, false)
	if err != nil {
		t.Fatal(err)
	}
	f.ownFile("docs", false, "Harbour Voices/voices.mkv", own)
	r := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: own.TMDBID, Purpose: domain.PurposeBetter})
	if err := f.st.LinkOwnTitle(t.Context(), own.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "Glasshouse", Year: 2015}); err != nil {
		t.Fatal(err)
	}
	// It does not answer for the title of TMDB either.
	if again := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Purpose: r.Purpose}); again.ID == r.ID || again.Unsure {
		t.Errorf("search %d, unsure %v", again.ID, again.Unsure)
	}
	receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if d := f.download(receipt.Download); d.Title.TMDBID != 1 || !d.Unsure {
		t.Errorf("%d, unsure %v", d.Title.TMDBID, d.Unsure)
	}
	// Also if both happen at the same time.
	id, _, err := f.st.AddDownload(t.Context(), store.Download{Title: own, Scope: domain.Scope{}, Purpose: domain.PurposeMissing, Identity: "late", Release: "x", Origin: domain.OriginPerson}, []int64{receipt.Download}, func(int64) (domain.Task, error) {
		return domain.Task{Type: "y", Key: "y"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := f.download(id); !d.Unsure {
		t.Error("the mark is missing")
	}
}

// The list of files can be reduced to those something was found for.
func TestFilesWithAnAlternative(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.files.WithAlternatives(f.Alternatives)
	found := f.file("movies", domain.RoleMovies, false, "Glasshouse (2015).mkv", media.MediaMovie, 1, 30, 1080, "de", "en")
	f.file("movies", domain.RoleMovies, false, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 1080, "de", "en")
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if strings.Contains(q.Get("query"), "{tmdbid:1}") {
			return []fakes.Offer{{Name: "Glasshouse.2015.German.DL.1080p.WEB.x265-GRP", Size: 5e9}}
		}
		return nil
	}
	f.surveyDaily(5)
	for range 3 {
		f.tick(surveyDay)
	}
	for who, want := range map[string][]int64{"loader": {found}, "viewer": nil} {
		actor := f.loader
		if who == "viewer" {
			actor = f.viewer
		}
		l, err := f.files.Files(t.Context(), actor, inventory.FileQuery{Better: true})
		if err != nil {
			t.Fatal(err)
		}
		if who == "viewer" { // for them it is no filter at all
			if l.Total != 2 || l.Better {
				t.Errorf("%d files", l.Total)
			}
			continue
		}
		var got []int64
		for _, r := range l.Rows {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%v, want %v, asked %q", got, want, f.asks())
		}
	}
}
