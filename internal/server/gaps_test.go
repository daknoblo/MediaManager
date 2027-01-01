package server

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// miss publishes a comparison in which a movie, a season and parts of a series of movies are
// missing.
func (f *accessFixture) miss(t *testing.T) {
	t.Helper()
	st, ctx := testStore(f.Server), t.Context()
	for _, v := range []media.VirtualEntry{{Type: media.Movie, TMDBID: 7, Title: "Glasshouse"}, {Type: media.Series, TMDBID: 11, Title: "Neon Harbour"}} {
		if err := st.MutateVirtual(ctx, v, false); err != nil {
			t.Fatal(err)
		}
	}
	_, revision, err := st.VirtualEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	season := 2
	id, err := st.StartScanRun(ctx)
	if err == nil {
		err = st.PublishScan(ctx, id, []media.Finding{
			{Kind: media.KindMissingMovie, MediaType: media.MediaMovie, TMDBID: 7, Title: "Glasshouse", Details: `{"releaseDate":"2018-03-01"}`},
			{Kind: media.KindMissingEpisodes, MediaType: media.MediaSeries, TMDBID: 11, Title: "Neon Harbour", SeasonNumber: &season, Details: `{"seasonNumber":2,"episodeCount":8,"missingEpisodes":[3,4],"airDates":{"3":"2016-01-01","4":"2016-01-08"}}`},
		}, nil, nil, nil, media.RunMetadata{Revision: revision})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestHidingGapsInTheInterface(t *testing.T) {
	f := newDownloadsFixture(t)
	f.miss(t)
	f.account(t, "viewer@example.com", domain.LibraryView)
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	f.account(t, "wisher@example.com", domain.Wish)
	const box = `name="gap" value="series:11:2`
	if html := f.page(t, "/gaps", "viewer@example.com"); !strings.Contains(html, "Neon Harbour") || strings.Contains(html, `name="gap"`) || !strings.Contains(html, "/gaps/hidden") {
		t.Error("a viewer sees gaps and cannot hide them")
	}
	if html := f.page(t, "/gaps", "loader@example.com"); !strings.Contains(html, box+`"`) || !strings.Contains(html, box+`:3"`) || !strings.Contains(html, `value="series:11"`) || !strings.Contains(html, `value="movie:7"`) {
		t.Error("something cannot be chosen")
	}
	hide := url.Values{"gap": {"series:11:2:3", "movie:7"}, "reason": {"not my taste"}, "back": {"/gaps"}}
	for who, code := range map[string]int{"viewer@example.com": http.StatusForbidden, "wisher@example.com": http.StatusForbidden} {
		if w := f.send("POST", "/gaps/hide", who, hide); w.Code != code {
			t.Errorf("%s: %d", who, w.Code)
		}
		if w := f.send("POST", "/gaps/show", who, url.Values{"id": {"1"}}); w.Code != code {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	if w := f.send("GET", "/gaps/hidden", "wisher@example.com", nil); w.Code != http.StatusForbidden {
		t.Errorf("%d", w.Code)
	}
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{}, "/gaps?gapsError=nothing"},
		{url.Values{"gap": {"series:11:x"}}, "/gaps?gapsError=invalid"},
		{url.Values{"gap": {"movie:7"}, "reason": {strings.Repeat("ä", 201)}}, "/gaps?gapsError=invalid"},
		{url.Values{"gap": {"movie:999"}, "back": {"/title/movie/7"}}, "/title/movie/7?gapsError=gone"},
		{url.Values{"gap": {"movie:7", "movie:999"}, "back": {"//elsewhere.example"}}, "/gaps?gapsError=gone"},
		{hide, "/gaps?gaps=hidden"},
	} {
		if w := f.send("POST", "/gaps/hide", "loader@example.com", c.form); w.Header().Get("Location") != c.want {
			t.Errorf("%v: %d %s", c.form, w.Code, w.Header().Get("Location"))
		}
	}
	html := f.page(t, "/gaps", "loader@example.com")
	if strings.Contains(html, box+`:3"`) || strings.Contains(html, `value="movie:7"`) || !strings.Contains(html, `value="series:11:2:4"`) {
		t.Error("the list does not follow")
	}
	if html := f.page(t, "/collection", "viewer@example.com"); strings.Count(html, "data-collection-hidden") != 1 {
		t.Error("the wanted movie does not say that it is hidden")
	}
	html = f.page(t, "/gaps/hidden", "viewer@example.com")
	if !strings.Contains(html, `data-hidden-gap="series:11:2:3"`) || !strings.Contains(html, `data-hidden-gap="movie:7"`) || !strings.Contains(html, "not my taste") || strings.Contains(html, "/gaps/show") {
		t.Error(html)
	}
	html = f.page(t, "/gaps/hidden", "loader@example.com")
	ids := regexp.MustCompile(`name="id" value="(\d+)" form="show-gaps"`).FindAllStringSubmatch(html, -1)
	if len(ids) != 2 {
		t.Fatalf("%v", ids)
	}
	if w := f.send("POST", "/gaps/show", "loader@example.com", url.Values{"id": {ids[0][1], ids[1][1]}}); w.Header().Get("Location") != "/gaps/hidden?gaps=shown" {
		t.Errorf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if html := f.page(t, "/gaps", "loader@example.com"); !strings.Contains(html, box+`:3"`) || !strings.Contains(html, `value="movie:7"`) {
		t.Error("they do not count again")
	}
	actions := map[string]int{}
	for _, e := range f.audited(t) {
		if e.Outcome == "ok" {
			actions[e.Action]++
		}
	}
	if actions["gaps.hide"] != 1 || actions["gaps.show"] != 1 {
		t.Errorf("%v", actions)
	}
}

func TestAnApprovedWishIsExplainedWhenHiding(t *testing.T) {
	f := newDownloadsFixture(t)
	f.miss(t)
	f.account(t, "viewer@example.com", domain.LibraryView)
	f.account(t, "wisher@example.com", domain.Wish)
	hide := url.Values{"gap": {"movie:7"}}
	f.send("POST", "/gaps/hide", testAdmin, hide)
	f.send("POST", "/wishes", "wisher@example.com", url.Values{"kind": {"movie"}, "id": {"7"}})
	if html := f.page(t, "/wishes?state=open", testAdmin); !strings.Contains(html, "data-wish-hidden") {
		t.Error("whoever decides does not learn that it is hidden")
	}
	if w := f.send("POST", "/wishes/1/decide", testAdmin, url.Values{"decision": {"approve"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	if html := f.page(t, "/gaps", testAdmin); !strings.Contains(html, `value="movie:7"`) {
		t.Error("the approved wish is swallowed")
	}
	if w := f.send("POST", "/gaps/hide", testAdmin, hide); w.Header().Get("Location") != "/gaps?gaps=hiddenWished" {
		t.Error(w.Header().Get("Location"))
	}
	if html := f.page(t, "/gaps/hidden", testAdmin); !strings.Contains(html, `data-hidden-state="wished"`) || !strings.Contains(html, "/wishes?state=approved") {
		t.Error("nobody is told why it counts")
	}
	if html := f.page(t, "/gaps/hidden", "viewer@example.com"); strings.Contains(html, "movie:7") {
		t.Error("a viewer learns about the wish")
	}
}

func TestTheRegularSearchInTheInterface(t *testing.T) {
	f := newDownloadsFixture(t)
	f.miss(t)
	f.account(t, "viewer@example.com", domain.LibraryView)
	f.account(t, "loader@example.com", domain.LibraryView, domain.Download)
	for value, want := range map[string]string{"0": "error=invalid", "201": "error=invalid", "x": "error=invalid", "10": "done=saved"} {
		if w := f.send("POST", "/settings/downloads/gaps", testAdmin, url.Values{"enabled": {"1"}, "per_day": {value}}); !strings.HasSuffix(w.Header().Get("Location"), want) {
			t.Errorf("%s: %s", value, w.Header().Get("Location"))
		}
	}
	if w := f.send("POST", "/settings/downloads/gaps", "loader@example.com", url.Values{"per_day": {"10"}}); w.Code != http.StatusForbidden || !f.cfg.Get().Downloads.Gaps.Enabled {
		t.Errorf("%d", w.Code)
	}
	html := f.runTasks(t, "loader@example.com", "/releases", "data-found=")
	if !strings.Contains(html, "Glasshouse.2015.1080p.WEB.x264-GRP") {
		t.Error("the release that fits best is not named")
	}
	id := regexp.MustCompile(`/releases/(\d+)/dismiss`).FindStringSubmatch(html)
	if id == nil {
		t.Fatal(html)
	}
	if html := f.page(t, "/progress", "loader@example.com"); !strings.Contains(html, "/releases/"+id[1]) {
		t.Error("nobody is asked to choose")
	}
	if html := f.page(t, "/progress", "viewer@example.com"); strings.Contains(html, "GRP") {
		t.Error("releases are for people who may load")
	}
	if html := f.page(t, "/gaps", "viewer@example.com"); !strings.Contains(html, "data-gap-search") {
		t.Error("nobody sees how far it is")
	}
	f.sab.Set(func() {
		if f.sab.Adds != 0 {
			t.Error("something was loaded")
		}
	})
	if w := f.send("POST", "/releases/"+id[1]+"/dismiss", "viewer@example.com", url.Values{}); w.Code != http.StatusForbidden {
		t.Error(w.Code)
	}
	if w := f.send("POST", "/releases/"+id[1]+"/dismiss", "loader@example.com", url.Values{}); w.Header().Get("Location") != "/releases?done=turnedDown" {
		t.Error(w.Header().Get("Location"))
	}
	if html := f.page(t, "/releases", "loader@example.com"); strings.Contains(html, "data-found=") {
		t.Error("it is still there")
	}
}
