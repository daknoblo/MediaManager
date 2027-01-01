package acquisition

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestCleanTerm(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"  Das   Boot ":           "Das Boot",
		"Große Haie & kleine":     "Große Haie kleine",
		"Spider-Man: No Way Home": "Spider-Man No Way Home",
		"M*A*S*H":                 "M A S H",
		"Mord -German":            "Mord German",
		`"Mord" !sample`:          "Mord sample",
		"{imdbid:tt1}":            "imdbid tt1",
		"a\x00b\r\nHost: x":       "a b Host x",
		"Le\u202eon":              "Le on",
		"l’été":                   "l'été",
		"e\u0301te\u0301":         "été",
		"進撃の巨人":                   "進撃の巨人",
	} {
		if got, err := CleanTerm(text); err != nil || got != want {
			t.Errorf("%q: %q, %v", text, got, err)
		}
	}
	for _, bad := range []string{"", "  ", "x", "{}", "-", "\x00", "\xff\xfe", "…!", strings.Repeat("a", 121), strings.Repeat(" ", 10_000)} {
		if got, err := CleanTerm(bad); !errors.Is(err, ErrTerm) {
			t.Errorf("%q: %q, %v", bad, got, err)
		}
	}
}

// asks returns the words of all questions so far.
func (f *fixture) asks() (out []string) {
	for _, q := range f.prow.Asked() {
		out = append(out, q.Get("type")+" "+q.Get("query"))
	}
	return out
}

func TestASearchForOtherWords(t *testing.T) {
	t.Parallel()
	one := &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"q", "imdbId", "tmdbId"}, TV: []string{"q", "season", "ep", "tvdbId"}, QueryLimit: 100}
	two := &fakes.Indexer{ID: 2, Name: "Two", QueryLimit: 100}
	f := newFixture(t, one, two)
	f.prow.Answer = func(url.Values) []fakes.Offer {
		return []fakes.Offer{
			{Name: "Glasshouse.2015.1080p.WEB.x264-SURE", Size: 5e9},
			{Name: "Glasshouse.1080p.WEB.x264-NOYEAR", Size: 5e9},
			{Name: "House.of.Glass.2015.1080p.WEB.x264-OTHER", Size: 5e9},
		}
	}
	r := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Term: " House of {Glass}: 2015 "})
	if got := f.asks(); !slices.Equal(got, []string{"search House of Glass 2015"}) || one.Queries != 1 || two.Queries != 1 {
		t.Fatalf("%q, %d and %d", got, one.Queries, two.Queries)
	}
	if r.Term != "House of Glass 2015" || r.Terms.Current != r.Term || r.Terms.Usual != "Glashaus 2015" || r.Terms.Remembered != "" || !slices.Contains(r.Terms.Suggested, "Glasshouse 2015") || !slices.Equal(r.Asked, []string{"House of Glass 2015"}) {
		t.Errorf("%+v %q", r.Terms, r.Asked)
	}
	if r.Fitting != 2 || len(r.Offers) != 6 {
		t.Fatalf("%d fit of %d", r.Fitting, len(r.Offers))
	}
	for i, o := range r.Offers {
		sure := strings.HasSuffix(o.Name, "SURE")
		marked := slices.ContainsFunc(o.Against, func(n note) bool { return n.Code == releases.OwnTerm })
		if o.Fits != sure || marked == sure || (i < 2) != sure || !o.ByTerm {
			t.Errorf("%d %s: fits %v, %+v", i, o.Name, o.Fits, o.Against)
		}
	}
	// Somebody can still decide for one of them.
	if receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[5].ID, false, true); err != nil || !receipt.Fresh {
		t.Errorf("%+v, %v", receipt, err)
	}
	// The same words again are no new question, other ones are.
	before := len(f.asks())
	if again := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Term: "House of Glass 2015"}); again.ID != r.ID || len(f.asks()) != before {
		t.Error("asked twice")
	}
	if plain := f.search(f.loader, movie); plain.ID == r.ID || plain.Term != "" || !slices.ContainsFunc(f.asks()[before:], func(q string) bool { return strings.Contains(q, "{imdbid:") }) {
		t.Errorf("the ordinary search: %+v, %q", plain.Search, f.asks()[before:])
	}
	for _, bad := range []SearchRequest{{Term: "!"}, {Keep: true}} {
		bad.Kind, bad.TMDBID = media.MediaMovie, 1
		if _, err := f.StartSearch(t.Context(), f.loader, bad); !errors.Is(err, ErrTerm) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for _, who := range []domain.Actor{f.viewer, f.wisher} {
		if _, err := f.StartSearch(t.Context(), who, SearchRequest{Kind: media.MediaMovie, TMDBID: 1, Term: "House"}); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", who.Label, err)
		}
		if err := f.ForgetTerm(t.Context(), who, media.MediaMovie, 1); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", who.Label, err)
		}
		if _, err := f.Remembered(t.Context(), who, media.MediaMovie, 1); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: %v", who.Label, err)
		}
	}
}

func TestARememberedTerm(t *testing.T) {
	t.Parallel()
	one := &fakes.Indexer{ID: 1, Name: "One", TV: []string{"tvdbId", "season"}, QueryLimit: 100}
	two := &fakes.Indexer{ID: 2, Name: "Two", QueryLimit: 100}
	f := newFixture(t, one, two)
	f.prow.Answer = func(q url.Values) []fakes.Offer {
		if q.Get("type") == "search" {
			return []fakes.Offer{{Name: "Port.of.Neon.S01.1080p.WEB.x264-GRP", Size: 3e9}}
		}
		return nil
	}
	season := SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}, Term: "Port of Neon", Keep: true}
	for _, numbered := range []string{"Port of Neon S01", "Port of Neon 1x02", "Port of Neon Staffel 1"} {
		bad := season
		bad.Term = numbered
		if _, err := f.StartSearch(t.Context(), f.loader, bad); !errors.Is(err, ErrTermNumber) {
			t.Errorf("%q: %v", numbered, err)
		}
	}
	r := f.search(f.loader, season)
	if got := f.asks(); !slices.Equal(got, []string{"search Port of Neon S01"}) || r.Terms.Remembered != "Port of Neon" || r.Terms.Number != "S01" || r.Fitting != 0 {
		t.Fatalf("%q, %+v, %d fit", got, r.Terms, r.Fitting)
	}
	// An ordinary search asks for the number of the title first, then for that, and for the real
	// name as well if that only brought up something else.
	f.prow.Set(func() { f.prow.Searches = nil })
	f.search(f.loader, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 2, Episode: 1}})
	if got := f.asks(); len(got) != 3 || !strings.HasPrefix(got[0], "tvsearch {tmdbid:1}{tvdbid:777}") || got[1] != "search Port of Neon S02E01" || got[2] != "search Neonhafen S02E01" {
		t.Errorf("%q", got)
	}

	// The regular search takes turns, with one question for each indexer.
	f.publish(wholeOne)
	f.gapsDaily(5)
	f.prow.Set(func() { f.prow.Searches = nil })
	for range 4 {
		n := one.Queries
		f.pass(61 * surveyDay)
		f.prow.Set(func() {
			if one.Queries != n+1 {
				t.Errorf("%d questions at once", one.Queries-n)
			}
		})
	}
	var byID, byTerm, byName int
	for _, q := range f.asks() {
		switch {
		case strings.Contains(q, "{tvdbid"):
			byID++
		case q == "search Port of Neon S01":
			byTerm++
		case q == "search Neonhafen S01":
			byName++
		default:
			t.Errorf("%q", q)
		}
	}
	if byID != 2 || byTerm != 2 || byName != 2 { // the indexer without numbers is asked for the name instead
		t.Errorf("%d, %d and %d of %q", byID, byTerm, byName, f.asks())
	}
	if len(f.results()) != 0 {
		t.Errorf("what is not certain waits for nobody: %+v", f.results())
	}

	if err := f.ForgetTerm(t.Context(), f.loader, media.MediaSeries, 1); err != nil {
		t.Fatal(err)
	}
	if term, err := f.Remembered(t.Context(), f.loader, media.MediaSeries, 1); err != nil || term != "" {
		t.Errorf("%q, %v", term, err)
	}
	// Remembering the usual name is the same as forgetting.
	f.search(f.loader, season)
	usual := season
	usual.Term, usual.Again = "neonhafen", true
	if r := f.search(f.loader, usual); r.Term != "" || r.Terms.Remembered != "" {
		t.Errorf("%+v", r.Terms)
	}
}

// A term chosen for something hidden is neither shown nor used where others could notice.
func TestTheTermOfSomethingHiddenStaysHidden(t *testing.T) {
	t.Parallel()
	f := newFixture(t, surveyIndexer())
	f.file("private", domain.RoleMovies, true, "Concealed (2015).mkv", media.MediaMovie, 2, 30, 720, "de")
	hidden := SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Purpose: domain.PurposeBetter, Term: "Secret Words", Keep: true}
	r := f.search(f.admin, hidden)
	if r.Terms.Remembered != "Secret Words" || !r.Concealed {
		t.Fatalf("%+v", r.Terms)
	}
	term := func(who domain.Actor) string {
		t.Helper()
		v, err := f.Remembered(t.Context(), who, media.MediaMovie, 2)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if term(f.loader) != "" || term(f.admin) != "Secret Words" {
		t.Errorf("%q and %q", term(f.loader), term(f.admin))
	}
	own := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: 2, Term: "My Words", Keep: true})
	if term(f.loader) != "My Words" || term(f.admin) != "Secret Words" || own.Terms.Remembered != "My Words" {
		t.Errorf("%q and %q", term(f.loader), term(f.admin))
	}
	// Searches in the background are for everybody.
	f.publish(gap{kind: media.MediaMovie, id: 2, date: "2015-03-01"})
	f.gapsDaily(5)
	f.prow.Set(func() { f.prow.Searches = nil })
	f.pass(time.Hour)
	f.pass(8 * surveyDay)
	if got := strings.Join(f.asks(), "|"); strings.Contains(got, "Secret") || !strings.Contains(got, "My Words") {
		t.Errorf("%s", got)
	}
	if err := f.ForgetTerm(t.Context(), f.loader, media.MediaMovie, 2); err != nil || term(f.loader) != "" || term(f.admin) != "Secret Words" {
		t.Errorf("%q and %q, %v", term(f.loader), term(f.admin), err)
	}
}

func TestATitleWithoutTMDBIsSearchedForByHand(t *testing.T) {
	t.Parallel()
	ix := &fakes.Indexer{ID: 1, Name: "One", Movie: []string{"q", "imdbId", "tmdbId"}, TV: []string{"q", "tvdbId", "tmdbId"}, QueryLimit: 100}
	f := newFixture(t, ix)
	f.prow.Answer = func(url.Values) []fakes.Offer {
		return []fakes.Offer{{Name: "Harbour.Voices.1080p.WEB.x264-GRP", Size: 5e9}, {Name: "Harbour.Voices.1998.1080p.WEB.x264-GRP", Size: 5e9}}
	}
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Harbour Voices", Year: 1998}, false)
	if err != nil {
		t.Fatal(err)
	}
	ask := SearchRequest{Kind: media.MediaMovie, TMDBID: own.TMDBID, Purpose: domain.PurposeBetter}
	if _, err := f.StartSearch(t.Context(), f.loader, ask); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a title nobody can see: %v", err)
	}
	f.ownFile("docs", false, "Harbour Voices/voices.mkv", own)
	r := f.search(f.loader, ask)
	if got := f.asks(); !slices.Equal(got, []string{"search Harbour Voices 1998"}) || r.Title.TMDBID != own.TMDBID || r.Title.Name != "Harbour Voices" || r.Purpose != domain.PurposeBetter || len(r.Have) != 1 {
		t.Fatalf("%q, %+v", got, r.Search)
	}
	for _, o := range r.Offers {
		if slices.ContainsFunc(o.Against, func(n note) bool { return n.Code == releases.OwnTerm }) == strings.Contains(o.Name, "1998") {
			t.Errorf("%s: %+v", o.Name, o.Against)
		}
	}
	receipt, err := f.Confirm(t.Context(), f.loader, r.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if d := f.step(receipt.Download); f.sab.Adds != 1 || d.Title.TMDBID != own.TMDBID || d.State != domain.DownloadQueued {
		t.Fatalf("%+v", d)
	}
	if other := f.search(f.loader, SearchRequest{Kind: media.MediaMovie, TMDBID: own.TMDBID, Term: "Stimmen im Hafen", Keep: true}); other.Terms.Remembered != "Stimmen im Hafen" {
		t.Errorf("%+v", other.Terms)
	}

	// Nobody ever looks for it without being asked.
	f.prow.Set(func() { f.prow.Searches = nil })
	f.gapsDaily(5)
	f.surveyDaily(5)
	for range 5 {
		f.pass(9 * surveyDay)
		f.tick(0)
		if err := f.searchWishes(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.asks(); len(got) != 0 {
		t.Errorf("%q", got)
	}

	// Once it turns out to be a title of TMDB, everything belongs to that.
	if err := f.st.LinkOwnTitle(t.Context(), own.TMDBID, media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "Glasshouse"}); err != nil {
		t.Fatal(err)
	}
	if d := f.download(receipt.Download); d.Title.TMDBID != 1 {
		t.Errorf("%+v", d.Title)
	}
	if term, err := f.Remembered(t.Context(), f.loader, media.MediaMovie, 1); err != nil || term != "Stimmen im Hafen" {
		t.Errorf("%q, %v", term, err)
	}
	if list, err := f.st.SearchesOf(t.Context(), media.MediaMovie, 1); err != nil || len(list) != 2 {
		t.Errorf("%d searches, %v", len(list), err)
	}
}

// ownFile stores a file of a title TMDB does not know.
func (f *fixture) ownFile(folder string, hidden bool, name string, own media.Title) {
	f.t.Helper()
	ctx := f.t.Context()
	d := domain.Folder{Path: folder, Role: domain.RoleDocs, AdminOnly: hidden}
	var err error
	if d.ID, err = f.st.AddFolder(ctx, d, func([]domain.Folder) error { return nil }); err != nil {
		f.t.Fatal(err)
	}
	parsed := naming.Parse(d.Role, name)
	if err := f.st.SaveSeen(ctx, d, naming.Version, []store.SeenFile{{Path: name, Size: 9e9, ModTime: 1, Name: &parsed}}); err != nil {
		f.t.Fatal(err)
	}
	open, err := f.st.Unexamined(ctx, d.ID, 99)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.SaveTechnical(ctx, open[0], domain.ProbeOK, "", 99, domain.Technical{Height: 1080, Width: 1920, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.AssignFiles(ctx, &own, []store.Assignment{{FileID: open[0].ID}}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.files.Refresh(ctx); err != nil {
		f.t.Fatal(err)
	}
}

type note = quality.Note

type model struct {
	answer string
	asked  []string
}

func (m *model) Ready() bool { return true }

func (m *model) Ask(_ context.Context, q ai.Question) (string, error) {
	m.asked = append(m.asked, q.User)
	return m.answer, nil
}

func TestTheModelOnlySuggests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := f.search(f.loader, movie)
	if _, err := f.AskTerm(t.Context(), f.loader, r.ID); !errors.Is(err, ai.ErrNotConfigured) || f.CanAsk() {
		t.Errorf("without a model: %v", err)
	}
	m := &model{answer: `{"terms":["The Glass House","{tmdbid:5}","-x","S01E02 Glass","The Glass House 2015","Glass\u0000Home","` + strings.Repeat("a", 200) + `"]}`}
	f.WithAI(m)
	n := len(f.asks())
	got, err := f.AskTerm(t.Context(), f.loader, r.ID)
	if err != nil || !slices.Equal(got, []string{"The Glass House 2015", "tmdbid 5 2015", "Glass Home 2015"}) {
		t.Errorf("%q, %v", got, err)
	}
	if len(f.asks()) != n || len(m.asked) != 1 || strings.Contains(m.asked[0], "GRP") || !strings.Contains(m.asked[0], "Glasshouse") {
		t.Errorf("%q, %q", f.asks()[n:], m.asked)
	}
	if _, err := f.AskTerm(t.Context(), f.viewer, r.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Error(err)
	}
	m.answer = "no JSON"
	if _, err := f.AskTerm(t.Context(), f.loader, r.ID); err == nil {
		t.Error("nonsense is an answer")
	}
}
