package demodata

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/history"
	"github.com/daknoblo/MediaManager/internal/identify"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/store"
)

// watched is an invented name in a viewing history.
type watched struct {
	name    string
	kind    string // of the title it stands for, empty if it is unclear
	id      int64
	title   string
	seasons []int // episodes watched per season
	guesses []store.Candidate
}

// seedPersonal adds what people get to see only for themselves: a history with
// unclear names, an import to look through, ratings, suggestions and wishes.
func seedPersonal(ctx context.Context, st *store.Store) error {
	guess := func(kind string, id int64, name string, year int) store.Candidate {
		return store.Candidate{Kind: kind, TMDBID: id, Name: name, Year: year, Score: 0.7}
	}
	for email, names := range map[string][]watched{
		"user@example.com": {
			{name: "Quarry Street", kind: media.MediaSeries, id: 980003, title: "Quarry Street", seasons: []int{8, 5}},
			{name: "Neon Harbour", kind: media.MediaSeries, id: 401, title: "Neon Harbour", seasons: []int{9, 9, 9}},
			{name: "Tidewater", kind: media.MediaMovie, id: 301, title: "Tidewater"},
			{name: "Kite Season", kind: media.MediaMovie, id: 305, title: "Kite Season"},
			{name: "Rook", guesses: []store.Candidate{guess(media.MediaMovie, 312, "Rook", 2010), guess(media.MediaMovie, 980002, "The Ninth Orchard", 2019)}},
			{name: "Harbourlight: Der Anfang", guesses: []store.Candidate{guess(media.MediaSeries, 405, "Harbourlight", 2015)}},
			{name: "Harbourlight: Die Rückkehr", guesses: []store.Candidate{guess(media.MediaSeries, 405, "Harbourlight", 2015)}},
			{name: "Lichter der Stadt Nord"},
		},
		"admin@example.com": {
			{name: "Chronicles of the Deep", kind: media.MediaSeries, id: 400, title: "Chronicles of the Deep", seasons: []int{8}},
			{name: "The Cartographer", kind: media.MediaMovie, id: 300, title: "The Cartographer"},
			{name: "Winterlight", guesses: []store.Candidate{guess(media.MediaMovie, 313, "Winterlight", 2011)}},
		},
	} {
		u, err := st.UserByEmail(ctx, email)
		if err != nil {
			return err
		}
		if err := seedHistory(ctx, st, u.ID, names, email == "user@example.com"); err != nil {
			return err
		}
	}

	user, err := st.UserByEmail(ctx, "user@example.com")
	if err != nil {
		return err
	}
	for id, rating := range map[int64]domain.Rating{301: domain.RatingFavorite, 305: domain.RatingDislike} {
		if err := st.SetRating(ctx, user.ID, media.Title{Kind: media.MediaMovie, TMDBID: id}, rating); err != nil {
			return err
		}
	}
	if err := seedSuggestions(ctx, st, user.ID, nil); err != nil {
		return err
	}
	return seedWishes(ctx, st)
}

// suggested are titles nobody has. Their numbers start with firstSuggested.
var suggested = []planning.Suggested{
	{Kind: media.MediaMovie, Name: "Tides of Glass", Date: "2017-03-09", Rating: 7.8, Reasons: []planning.Reason{{Code: planning.ReasonLiked, Names: []string{"Tidewater"}}},
		Offers: []media.Offer{{ProviderID: 9001, Kind: media.OfferFlatrate}}},
	{Kind: media.MediaSeries, Name: "Brickyard Lane", Date: "2020-10-02", Rating: 8.1, Reasons: []planning.Reason{{Code: planning.ReasonWatched, Names: []string{"Quarry Street", "Neon Harbour"}}, {Code: planning.ReasonGenres, Names: []string{"Drama", "Mystery"}}},
		Offers: []media.Offer{{ProviderID: 9003, Kind: media.OfferFlatrate}}},
	{Kind: media.MediaMovie, Name: "Orchard of Echoes", Date: "2021-06-18", Rating: 7.2, Reasons: []planning.Reason{{Code: planning.ReasonFollowed, Names: []string{"The Ninth Orchard"}}}},
	{Kind: media.MediaSeries, Name: "Low Tide Radio", Date: "2023-01-20", Rating: 7.5, Reasons: []planning.Reason{{Code: planning.ReasonGenres, Names: []string{"Drama"}}},
		Offers: []media.Offer{{ProviderID: 9005, Kind: media.OfferFree}}},
}

const firstSuggested = 981001

// seedSuggestions replaces the suggestions of a person. With adapt, each is changed before.
func seedSuggestions(ctx context.Context, st *store.Store, userID int64, adapt func(*planning.Suggested)) error {
	epoch, err := st.HistoryEpoch(ctx, userID)
	if err != nil {
		return err
	}
	var suggestions []store.Suggestion
	for i, s := range suggested {
		s.TMDBID, s.Region, s.Overview = firstSuggested+int64(i), seedRegion, "An invented title for the review of the interface."
		if adapt != nil {
			adapt(&s)
		}
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		suggestions = append(suggestions, store.Suggestion{Kind: s.Kind, TMDBID: s.TMDBID, Score: float64(9 - i), Data: data})
	}
	return st.ReplaceSuggestions(ctx, userID, store.SuggestedByRules, epoch, "", suggestions)
}

func seedHistory(ctx context.Context, st *store.Store, userID int64, names []watched, apply bool) error {
	var titles []store.ImportTitle
	var rows []store.ImportRow
	day := time.Now().AddDate(0, 0, -200)
	line := func(key, title string, season, number int) {
		day = day.AddDate(0, 0, 2)
		rows = append(rows, store.ImportRow{Key: key, Dedupe: fmt.Sprintf("seed-%d", len(rows)), Title: title, Date: day.Format(time.DateOnly), Season: season, Number: number})
	}
	byKey := map[string]watched{}
	for _, n := range names {
		first, _, _ := strings.Cut(n.name, ":")
		t := store.ImportTitle{Key: "title " + identify.Identity(n.name), Name: n.name, Cluster: identify.Identity(first), Series: len(n.seasons) > 0}
		titles, byKey[t.Key] = append(titles, t), n
		if !t.Series {
			line(t.Key, n.name, 0, 0)
		}
		for s, episodes := range n.seasons {
			for e := 1; e <= episodes; e++ {
				line(t.Key, fmt.Sprintf("%s: Season %d: Episode %d", n.name, s+1, e), s+1, e)
			}
		}
	}
	if _, err := st.AddImport(ctx, userID, store.Import{Source: "netflix", Language: "de", Skipped: 3}, titles, rows); err != nil {
		return err
	}
	open, err := st.UnmatchedTitles(ctx, userID)
	if err != nil {
		return err
	}
	for _, t := range open {
		n := byKey[t.Key]
		m := store.Match{State: domain.MatchReview, Candidates: n.guesses}
		if n.kind != "" {
			m = store.Match{State: domain.MatchFound, Title: media.Title{Kind: n.kind, TMDBID: n.id, Name: n.title}, Confidence: 0.98, Episodes: map[int64]store.EpisodeRef{}}
			lines, err := st.ImportRows(ctx, userID, t.ID)
			if err != nil {
				return err
			}
			for _, r := range lines {
				if r.Season > 0 {
					m.Episodes[r.ID] = store.EpisodeRef{Season: r.Season, Number: r.Number}
				}
			}
		}
		if err := st.SaveMatch(ctx, userID, t.ID, m); err != nil {
			return err
		}
	}
	if err := st.FinishMatching(ctx, userID); err != nil || !apply {
		return err
	}
	return st.ApplyImport(ctx, userID, domain.Task{Type: history.TaskDigest, Key: fmt.Sprintf("%s:%d", history.TaskDigest, userID), Payload: json.RawMessage(fmt.Sprintf(`{"user":%d}`, userID))})
}

func seedWishes(ctx context.Context, st *store.Store) error {
	wisher, err := st.UserByEmail(ctx, "wisher@example.com")
	if err != nil {
		return err
	}
	admin, err := st.UserByEmail(ctx, "admin@example.com")
	if err != nil {
		return err
	}
	for _, w := range []struct {
		title  media.Title
		season int
		note   string
		state  domain.WishState
		answer string
	}{
		{media.Title{Kind: media.MediaMovie, TMDBID: 980002}, 0, "For the long weekend", domain.WishOpen, ""},
		{media.Title{Kind: media.MediaSeries, TMDBID: 980003}, 2, "", domain.WishOpen, ""},
		{media.Title{Kind: media.MediaSeries, TMDBID: 980004}, 0, "", domain.WishRejected, "It is on a service we have"},
		{media.Title{Kind: media.MediaMovie, TMDBID: 980001}, 0, "", domain.WishApproved, ""},
	} {
		if err := st.AddWish(ctx, wisher.ID, w.title, w.season, w.note); err != nil {
			return err
		}
		if w.state == domain.WishOpen {
			continue
		}
		own, err := st.WishesOf(ctx, wisher.ID, 10)
		if err != nil {
			return err
		}
		for _, o := range own {
			if o.Title.Key() == w.title.Key() {
				if err := st.DecideWish(ctx, o.ID, admin.ID, w.state, w.answer); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
