package planning

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// tasteWorld adds titles with recommendations to the usual answers.
func tasteWorld(f *fixture) {
	for path, body := range map[string]string{
		"/movie/2/recommendations": `{"results":[{"id":50,"title":"Fits best","genre_ids":[80],"vote_average":8,"vote_count":900,"release_date":"2020-01-01"},
			{"id":51,"title":"Already owned","genre_ids":[80],"vote_average":8,"vote_count":900},{"id":1,"title":"Alpha","vote_average":8,"vote_count":900},
			{"id":52,"title":"Never again","genre_ids":[80],"vote_average":9,"vote_count":900},{"id":53,"title":"Hardly known","genre_ids":[27],"vote_average":3,"vote_count":2}]}`,
		"/tv/3/recommendations": `{"results":[{"id":60,"name":"Next series","genre_ids":[80],"vote_average":7,"vote_count":300,"first_air_date":"2021-01-01"}]}`,
		"/movie/50":             `{"id":50,"title":"Fits best","watch/providers":{"results":{"DE":{"flatrate":[{"provider_id":8}],"rent":[{"provider_id":2}]}}}}`,
		"/tv/60":                `{"id":60,"name":"Next series","watch/providers":{"results":{"DE":{"buy":[{"provider_id":9}]}}}}`,
	} {
		f.tmdb.bodies[path] = body
	}
}

// watch adds a title to a history as an accepted import does.
func (f *fixture) watch(t *testing.T, who domain.Actor, title media.Title, days ...string) {
	t.Helper()
	names := []store.ImportTitle{{Name: title.Name, Key: title.Name, Cluster: title.Name}}
	var rows []store.ImportRow
	for _, day := range days {
		rows = append(rows, store.ImportRow{Key: title.Name, Dedupe: title.Name + day, Title: title.Name, Date: day})
	}
	if _, err := f.st.AddImport(t.Context(), who.UserID, store.Import{Source: "test"}, names, rows); err != nil {
		t.Fatal(err)
	}
	open, err := f.st.UnmatchedTitles(t.Context(), who.UserID)
	if err != nil || len(open) != 1 {
		t.Fatalf("%+v, %v", open, err)
	}
	if err := f.st.SaveMatch(t.Context(), who.UserID, open[0].ID, store.Match{State: domain.MatchFound, Title: title, Confidence: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.FinishMatching(t.Context(), who.UserID); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ApplyImport(t.Context(), who.UserID, domain.Task{Type: "none", Lane: "none"}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) known(t *testing.T, title media.Title) media.Title {
	t.Helper()
	title.Language, title.Region, title.FetchedAt, title.ExpiresAt = "de-DE", "DE", time.Now(), time.Now().Add(time.Hour)
	if err := f.st.SaveTitle(t.Context(), title); err != nil {
		t.Fatal(err)
	}
	return title
}

func suggestedNames(list []Suggested) []string {
	var out []string
	for _, s := range list {
		out = append(out, s.Name)
	}
	return out
}

func TestSuggestionsFollowTheOwnTasteAndLeaveOutWhatIsKnown(t *testing.T) {
	f := newFixture(t)
	tasteWorld(f)
	crime := []media.Genre{{ID: 80, Name: "Krimi"}}
	beta := f.known(t, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Beta", Genres: crime})
	f.known(t, media.Title{Kind: media.MediaSeries, TMDBID: 3, Name: "Gamma", Genres: crime})
	f.own(t, media.Item{Name: "Already owned", Type: media.Movie, ProviderIDs: map[string]string{"Tmdb": "51"}})
	f.watch(t, f.alice, beta, inDays(-3))
	f.set(t, f.alice, media.MediaSeries, 3, domain.StatusWatching)
	f.set(t, f.alice, media.MediaMovie, 1, domain.StatusDropped)
	if err := f.Dismiss(t.Context(), f.alice, media.MediaMovie, 52, true); err != nil {
		t.Fatal(err)
	}
	if err := f.suggest(t.Context(), f.alice.UserID); err != nil {
		t.Fatal(err)
	}
	get := func(who domain.Actor, q SuggestionQuery) Suggestions {
		t.Helper()
		s, err := f.Suggested(t.Context(), who, q)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := get(f.alice, SuggestionQuery{})
	names := suggestedNames(s.Rules)
	if len(names) != 3 || names[2] != "Hardly known" || !slices.Contains(names, "Fits best") || !slices.Contains(names, "Next series") || s.Built.IsZero() || s.Building {
		t.Fatalf("%v, %+v", names, s)
	}
	for _, item := range s.Rules {
		switch item.Name {
		case "Fits best":
			if len(item.Reasons) != 2 || item.Reasons[0].Code != ReasonWatched || item.Reasons[0].Names[0] != "Beta" || item.Reasons[1].Names[0] != "Krimi" {
				t.Errorf("reasons: %+v", item.Reasons)
			}
		case "Next series":
			if item.Reasons[0].Code != ReasonFollowed || item.Reasons[0].Names[0] != "Gamma" {
				t.Errorf("reasons: %+v", item.Reasons)
			}
		}
	}
	// Nobody else gets them, and the shared title model does not know them.
	if other := get(f.bob, SuggestionQuery{}); len(other.Rules) != 0 || other.Basis || other.Building {
		t.Fatalf("bob: %+v", other)
	}
	if stored, err := f.st.Title(t.Context(), media.MediaMovie, 50, store.UseNone); err != nil || stored != nil {
		t.Fatalf("the suggestion is visible in the shared model: %+v, %v", stored, err)
	}

	// Changes show at once, without building anything again.
	f.watch(t, f.alice, media.Title{Kind: media.MediaSeries, TMDBID: 60, Name: "Next series"}, inDays(-1))
	if names := suggestedNames(get(f.alice, SuggestionQuery{}).Rules); slices.Contains(names, "Next series") {
		t.Fatalf("a watched title is still suggested: %v", names)
	}
	if err := f.AllowDismissed(t.Context(), f.alice); err != nil {
		t.Fatal(err)
	}

	// Limited to services, only what they have without paying per title remains.
	if _, err := f.queue.Enqueue(t.Context(), tasks.Request{Type: TaskProviders}); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if err := f.SetProviders(t.Context(), f.alice, map[string]domain.ProviderChoice{"netflix": {Subscribed: true}, "amazon-prime-video": {Wanted: true}}); err != nil {
		t.Fatal(err)
	}
	mine := get(f.alice, SuggestionQuery{Scope: ScopeSubscribed})
	if names := suggestedNames(mine.Rules); len(names) != 1 || names[0] != "Fits best" || mine.Hidden == 0 || len(mine.Rules[0].Providers) != 1 {
		t.Fatalf("subscriptions: %v, %+v", names, mine)
	}
}

func TestRatingsGuideSuggestions(t *testing.T) {
	f := newFixture(t)
	tasteWorld(f)
	f.known(t, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Beta"})
	if err := f.Rate(t.Context(), f.alice, media.MediaMovie, 2, domain.RatingFavorite); err != nil {
		t.Fatal(err)
	}
	if err := f.Rate(t.Context(), f.alice, media.MediaMovie, 2, 7); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	tasted, err := f.taste(t.Context(), f.alice.UserID)
	if err != nil || len(tasted.seeds) != 1 || tasted.seeds[0].code != ReasonLiked {
		t.Fatalf("%+v, %v", tasted, err)
	}
	if err := f.Rate(t.Context(), f.alice, media.MediaMovie, 2, domain.RatingDislike); err != nil {
		t.Fatal(err)
	}
	if tasted, err = f.taste(t.Context(), f.alice.UserID); err != nil || len(tasted.seeds) != 0 || len(tasted.avoid) != 1 {
		t.Fatalf("a disliked title still recommends others: %+v, %v", tasted, err)
	}
	if d, err := f.Title(t.Context(), f.alice, media.MediaMovie, 2, -1); err != nil || d.Rating != domain.RatingDislike {
		t.Fatalf("%+v, %v", d.Rating, err)
	}
	if d, err := f.Title(t.Context(), f.bob, media.MediaMovie, 2, -1); err != nil || d.Rating != domain.RatingNone {
		t.Fatalf("somebody else's rating is visible: %+v, %v", d.Rating, err)
	}
}

func TestModelGetsOnlyTitlesAndGenresAfterConsent(t *testing.T) {
	f := newFixture(t)
	tasteWorld(f)
	var received []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		received = append(received, string(raw))
		answer, _ := json.Marshal(`{"suggestions":[
			{"title":"Beta","type":"movie","year":2001,"reason":"known already"},
			{"title":"Invented by the model","type":"movie","year":2020,"reason":"does not exist"},
			{"title":"Gamma","type":"series","year":2020,"reason":"Passt\n gut <b>dazu</b>."},
			{"title":"Gamma","type":"series","year":1950,"reason":"wrong year"}]}`)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":`+string(answer)+`}}]}`)
	}))
	defer model.Close()
	// The model is asked over the real transport, TMDB is not.
	tmdbOnly := f.tmdb
	http.DefaultTransport = splitTransport{model.URL, http.DefaultTransport.(*world), &http.Transport{}}
	tmdbOnly.bodies["/search/tv"] = `{"results":[{"id":3,"name":"Gamma","first_air_date":"2020-01-01"}]}`
	tmdbOnly.bodies["/search/movie"] = `{"results":[{"id":2,"title":"Beta","release_date":"2001-01-01"}]}`

	settings := f.cfg.Get()
	settings.AI = config.AISettings{Enabled: true, Endpoint: model.URL + "/v1", Model: "m"}
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	f.WithAI(ai.New(f.cfg, foundry.Identity{}, nil))
	beta := f.known(t, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Beta", Genres: []media.Genre{{ID: 80, Name: "Krimi"}}})
	day := inDays(-3)
	f.watch(t, f.alice, beta, day)

	if err := f.suggestAI(t.Context(), f.alice.UserID); err != nil || len(received) != 0 {
		t.Fatalf("asked without consent: %v, %v", received, err)
	}
	if s, err := f.Suggested(t.Context(), f.alice, SuggestionQuery{}); err != nil || s.Consent || s.Service == "" || len(received) != 0 {
		t.Fatalf("%+v, %v", s, err)
	}
	if err := f.AllowAI(t.Context(), f.alice, true, f.ai.DestinationID()); err != nil {
		t.Fatal(err)
	}
	// Opening the page while the model is being asked must not ask it again.
	if _, err := f.st.ClaimTask(t.Context(), time.Now().Add(time.Minute), []string{personalLane}); err != nil {
		t.Fatal(err)
	}
	if s, err := f.Suggested(t.Context(), f.alice, SuggestionQuery{}); err != nil || !s.BusyAI {
		t.Fatalf("%+v, %v", s, err)
	}
	if open, err := f.st.OpenTasks(t.Context(), TaskSuggestAI); err != nil || len(open) != 1 {
		t.Fatalf("%d requests to the model, %v", len(open), err)
	}
	if err := f.suggestAI(t.Context(), f.alice.UserID); err != nil || len(received) != 1 {
		t.Fatalf("%v, %v", received, err)
	}
	sent := received[0]
	if !strings.Contains(sent, "Beta") || !strings.Contains(sent, "Krimi") {
		t.Fatalf("the model learns nothing: %s", sent)
	}
	for _, secret := range []string{day, day[:7], "alice", "example.com", f.alice.Label} {
		if strings.Contains(sent, secret) {
			t.Errorf("%q was sent to the model", secret)
		}
	}
	s, err := f.Suggested(t.Context(), f.alice, SuggestionQuery{})
	if err != nil || len(s.AI) != 1 || s.AI[0].TMDBID != 3 || s.AI[0].Text != "Passt gut <b>dazu</b>." {
		t.Fatalf("%+v, %v", s.AI, err)
	}

	// Another service needs another consent, and withdrawing removes the results.
	settings.AI.Endpoint = "https://elsewhere.example.test/v1"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if s, err = f.Suggested(t.Context(), f.alice, SuggestionQuery{}); err != nil || s.Consent || len(s.AI) != 0 {
		t.Fatalf("consent carried over to another service: %+v, %v", s, err)
	}
	// The page still showed the first service when the person agreed.
	model.Config.Handler = http.NotFoundHandler()
	settings.AI.Endpoint = model.URL + "/v1"
	if err := f.AllowAI(t.Context(), f.bob, true, s.ServiceID+"x"); !errors.Is(err, ErrServiceChanged) {
		t.Fatalf("agreed to a service the person never saw: %v", err)
	}
	if _, _, given, err := f.AIConsent(t.Context(), f.bob); err != nil || given {
		t.Fatalf("%v, %v", given, err)
	}
	if err := f.AllowAI(t.Context(), f.alice, false, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := f.st.Suggestions(t.Context(), f.alice.UserID, store.SuggestedByAI); err != nil || len(n) != 0 {
		t.Fatalf("%+v, %v", n, err)
	}
	if err := f.suggestAI(t.Context(), f.alice.UserID); err != nil || len(received) != 1 {
		t.Fatalf("asked after consent was withdrawn: %d, %v", len(received), err)
	}
}

// Between the start of the task and its request, the person changes their mind.
func TestWithdrawnConsentStopsARunningRequest(t *testing.T) {
	for name, change := range map[string]func(*fixture) error{
		"consent withdrawn": func(f *fixture) error { return f.AllowAI(t.Context(), f.alice, false, "") },
		"history deleted":   func(f *fixture) error { return f.st.DeleteHistory(t.Context(), f.alice.UserID) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tasteWorld(f)
			asked := 0
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked++
				if err := change(f); err != nil {
					t.Error(err)
				}
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer model.Close()
			http.DefaultTransport = splitTransport{model.URL, http.DefaultTransport.(*world), &http.Transport{}}
			settings := f.cfg.Get()
			settings.AI = config.AISettings{Enabled: true, Endpoint: model.URL + "/v1", Model: "m"}
			if err := f.cfg.Save(settings); err != nil {
				t.Fatal(err)
			}
			f.WithAI(ai.New(f.cfg, foundry.Identity{}, nil))
			f.watch(t, f.alice, f.known(t, media.Title{Kind: media.MediaMovie, TMDBID: 2, Name: "Beta"}), inDays(-3))
			if err := f.AllowAI(t.Context(), f.alice, true, f.ai.DestinationID()); err != nil {
				t.Fatal(err)
			}
			if err := f.suggestAI(t.Context(), f.alice.UserID); err != nil || asked != 1 {
				t.Fatalf("%d requests, %v", asked, err)
			}
		})
	}
}

type splitTransport struct {
	model string
	tmdb  *world
	real  http.RoundTripper
}

func (s splitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.String(), s.model) {
		return s.real.RoundTrip(r)
	}
	return s.tmdb.RoundTrip(r)
}

func TestSubscriptionCheckTellsWhatWouldBeMissed(t *testing.T) {
	f := newFixture(t)
	if _, err := f.queue.Enqueue(t.Context(), tasks.Request{Type: TaskProviders}); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if err := f.SetProviders(t.Context(), f.alice, map[string]domain.ProviderChoice{"netflix": {Subscribed: true}, "amazon-prime-video": {Subscribed: true}}); err != nil {
		t.Fatal(err)
	}
	offer := func(kind string, ids ...int64) []media.Offer {
		var out []media.Offer
		for _, id := range ids {
			out = append(out, media.Offer{ProviderID: id, Kind: kind})
		}
		return out
	}
	next := &media.Episode{Season: 2, Number: 1, AirDate: inDays(20)}
	for _, v := range []media.Title{
		{Kind: media.MediaSeries, TMDBID: 11, Name: "Only here, goes on", NextEpisode: next, Offers: offer(media.OfferFlatrate, 8)},
		{Kind: media.MediaMovie, TMDBID: 12, Name: "Only here, watched", Offers: offer(media.OfferFlatrate, 1796)}, // plan with ads
		{Kind: media.MediaMovie, TMDBID: 13, Name: "On both", Offers: offer(media.OfferFlatrate, 8, 9)},
		{Kind: media.MediaMovie, TMDBID: 14, Name: "Owned", Offers: offer(media.OfferFlatrate, 8)},
		{Kind: media.MediaMovie, TMDBID: 15, Name: "Only to rent", Offers: offer(media.OfferRent, 9)},
		{Kind: media.MediaMovie, TMDBID: 16, Name: "Elsewhere", Offers: offer(media.OfferFlatrate, 8, 2303)},
	} {
		f.watch(t, f.alice, f.known(t, v), inDays(-int(v.TMDBID)))
	}
	f.watch(t, f.alice, media.Title{Kind: media.MediaMovie, TMDBID: 17, Name: "Not loaded yet"}, inDays(-1))
	f.own(t, media.Item{Name: "Owned", Type: media.Movie, ProviderIDs: map[string]string{"Tmdb": "14"}})

	c, err := f.CheckSubscriptions(t.Context(), f.alice)
	if err != nil || len(c.Services) != 2 {
		t.Fatalf("%+v, %v", c, err)
	}
	names := func(items []CheckItem) string {
		var out []string
		for _, i := range items {
			out = append(out, i.Title.Name)
		}
		return strings.Join(out, ", ")
	}
	netflix := c.Services[0]
	if netflix.Service.Key != "netflix" || names(netflix.Only) != "Only here, goes on, Only here, watched, Elsewhere" || names(netflix.Also) != "On both" || names(netflix.Owned) != "Owned" {
		t.Fatalf("only %q, also %q, owned %q", names(netflix.Only), names(netflix.Also), names(netflix.Owned))
	}
	if Relevant(netflix.Only) != 1 || len(netflix.Only[2].Elsewhere) != 1 || netflix.Also[0].Instead[0].Provider.Name != "Amazon Prime Video" {
		t.Fatalf("%+v", netflix)
	}
	if prime := c.Services[1]; len(prime.Only) != 0 || names(prime.Also) != "On both" {
		t.Fatalf("renting is no subscription: %+v", prime)
	}
	if c.Titles != 7 || c.Unknown != 1 || c.Nowhere != 1 {
		t.Fatalf("%+v", c)
	}
	if c, err = f.CheckSubscriptions(t.Context(), f.bob); err != nil || c.Titles != 0 || len(c.Services) != 0 {
		t.Fatalf("bob: %+v, %v", c, err)
	}
}
