package demodata

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

const seedRegion = "DE"

// seedProviders are invented streaming services with typical variants.
var seedProviders = []domain.Provider{
	{ID: 9001, Name: "Streamly", Group: "streamly"},
	{ID: 9002, Name: "Streamly with Ads", Group: "streamly"},
	{ID: 9003, Name: "Cinebox", Group: "cinebox"},
	{ID: 9004, Name: "Cinebox Amazon Channel", Group: "cinebox"},
	{ID: 9005, Name: "Mediathek Example", Group: "mediathek-example"},
	{ID: 9006, Name: "Rent-a-Film", Group: "rent-a-film"},
}

// seedPlanning fills the title model, the providers and the lists of two
// accounts, so that planning can be reviewed without TMDB.
func seedPlanning(ctx context.Context, st *store.Store, stats []media.MediaStat, upcoming []media.UpcomingItem) error {
	now := time.Now()
	day := func(offset int) string { return now.AddDate(0, 0, offset).Format(time.DateOnly) }
	save := func(t media.Title) error {
		t.Language, t.Region = "en-US", seedRegion
		t.FetchedAt, t.ExpiresAt = now, now.AddDate(0, 1, 0)
		return st.SaveTitle(ctx, t)
	}
	for i, m := range stats {
		t := media.Title{Kind: m.Type, TMDBID: m.TMDBID, Name: m.Title, Year: m.Year, ReleaseDate: fmt.Sprintf("%d-05-01", cmp.Or(m.Year, 2012)), Rating: m.Rating, Votes: 100,
			Runtime: m.Runtime, Overview: "An invented title for the review of the interface.", Status: "Ended",
			Offers: []media.Offer{{ProviderID: seedProviders[i%4].ID, Kind: media.OfferFlatrate}, {ProviderID: 9006, Kind: media.OfferRent}}}
		for g, name := range m.Genres {
			t.Genres = append(t.Genres, media.Genre{ID: g + 1, Name: name})
		}
		for _, sn := range m.Seasons {
			t.Seasons = append(t.Seasons, media.Season{Number: sn.Number, EpisodeCount: sn.Total})
		}
		var coming []media.Episode
		for _, u := range upcoming {
			if u.Kind == media.UpcomingEpisode && m.Type == media.MediaSeries && u.TMDBID == m.TMDBID {
				coming = append(coming, media.Episode{Season: u.SeasonNumber, Number: u.EpisodeNumber, Name: u.Title, AirDate: u.ReleaseDate})
			}
		}
		if len(coming) > 0 {
			t.Status, t.NextEpisode = "Returning Series", &coming[0]
			t.Seasons = append(t.Seasons, media.Season{Number: coming[0].Season, EpisodeCount: len(coming)})
		}
		if err := save(t); err != nil {
			return err
		}
		if len(coming) > 0 {
			if err := st.SaveSeason(ctx, m.TMDBID, media.Season{Number: coming[0].Season, Episodes: coming, Language: "en-US", FetchedAt: now, ExpiresAt: now.AddDate(0, 1, 0)}); err != nil {
				return err
			}
		}
	}
	// Titles nobody owns.
	for i, t := range []media.Title{
		{Kind: media.MediaMovie, Name: "Lanterns over Aster", ReleaseDate: day(18), Releases: []media.Release{{Kind: media.ReleaseCinema, Date: day(18)}, {Kind: media.ReleaseDigital, Date: day(75)}}},
		{Kind: media.MediaMovie, Name: "The Ninth Orchard", ReleaseDate: "2019-02-14", Offers: []media.Offer{{ProviderID: 9001, Kind: media.OfferFlatrate}}},
		{Kind: media.MediaSeries, Name: "Quarry Street", ReleaseDate: "2022-09-01", Status: "Returning Series", NextEpisode: &media.Episode{Season: 3, Number: 1, Name: "Return", AirDate: day(6)},
			Seasons: []media.Season{{Number: 1, EpisodeCount: 8}, {Number: 2, EpisodeCount: 8}}, Offers: []media.Offer{{ProviderID: 9003, Kind: media.OfferFlatrate}, {ProviderID: 9005, Kind: media.OfferFree}}},
		{Kind: media.MediaSeries, Name: "Signal Hill", ReleaseDate: "2015-01-10", Status: "Ended", Seasons: []media.Season{{Number: 1, EpisodeCount: 10}}},
	} {
		t.TMDBID, t.Rating, t.Votes, t.Overview = 980001+int64(i), 7.4, 100, "An invented title nobody owns yet."
		if err := save(t); err != nil {
			return err
		}
	}

	for i, v := range suggested {
		if err := save(media.Title{Kind: v.Kind, TMDBID: firstSuggested + int64(i), Name: v.Name, ReleaseDate: v.Date, Rating: v.Rating, Votes: 100, Offers: v.Offers, Status: "Ended", Overview: "An invented title nobody owns yet."}); err != nil {
			return err
		}
	}

	providers := make([]domain.Provider, len(seedProviders))
	for i, p := range seedProviders {
		p.Priority, p.Movies, p.Series = i, true, true
		providers[i] = p
	}
	if err := st.ReplaceProviders(ctx, seedRegion, providers); err != nil {
		return err
	}
	type pick struct {
		kind   string
		id     int64
		status domain.WatchStatus
	}
	for email, list := range map[string][]pick{
		"admin@example.com": {{media.MediaSeries, 400, domain.StatusWatching}, {media.MediaSeries, 402, domain.StatusPlanned}, {media.MediaMovie, 300, domain.StatusWatched}},
		"user@example.com": {{media.MediaSeries, 980003, domain.StatusWatching}, {media.MediaSeries, 404, domain.StatusWatching}, {media.MediaMovie, 980001, domain.StatusPlanned},
			{media.MediaMovie, 980002, domain.StatusPlanned}, {media.MediaMovie, 303, domain.StatusWatched}, {media.MediaSeries, 980004, domain.StatusDropped}},
	} {
		u, err := st.UserByEmail(ctx, email)
		if err != nil {
			return err
		}
		for _, p := range list {
			if err := st.SetUserTitle(ctx, u.ID, media.Title{Kind: p.kind, TMDBID: p.id}, p.status, nil); err != nil {
				return err
			}
		}
		choice := map[string]domain.ProviderChoice{"streamly": {Subscribed: true, Wanted: true}, "cinebox": {Wanted: true}}
		if err := st.SetUserProviders(ctx, u.ID, choice); err != nil {
			return err
		}
	}
	return nil
}
