package titles

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Inventory returns the title model as the gap search uses it: stored titles are
// good enough even when outdated, because maintenance refreshes them in small
// steps. Only unknown titles cause a request.
func (s *Service) Inventory(settings config.Settings) *Inventory {
	return &Inventory{s: s, settings: settings, api: s.api(settings)}
}

// Inventory answers the gap search from the title model.
type Inventory struct {
	s        *Service
	settings config.Settings
	api      API
}

// Movie returns a movie of the title model.
func (v *Inventory) Movie(ctx context.Context, id int64) (tmdb.Movie, error) {
	t, err := v.title(ctx, media.MediaMovie, id, func(ctx context.Context) (media.Title, time.Time, error) {
		var m tmdb.Movie
		if at, ok := v.s.legacy(ctx, v.settings, "/movie/"+strconv.FormatInt(id, 10), &m); ok && m.ID == id {
			return fromMovie(m, ""), at, nil
		}
		m, err := v.api.Movie(ctx, id)
		return fromMovie(m, v.settings.TMDB.Region), time.Time{}, err
	})
	return toMovie(t), err
}

// TV returns a series of the title model.
func (v *Inventory) TV(ctx context.Context, id int64) (tmdb.TVShow, error) {
	t, err := v.title(ctx, media.MediaSeries, id, func(ctx context.Context) (media.Title, time.Time, error) {
		var tv tmdb.TVShow
		if at, ok := v.s.legacy(ctx, v.settings, "/tv/"+strconv.FormatInt(id, 10), &tv); ok && tv.ID == id {
			return fromSeries(tv, ""), at, nil
		}
		tv, err := v.api.TV(ctx, id)
		return fromSeries(tv, v.settings.TMDB.Region), time.Time{}, err
	})
	return toSeries(t), err
}

func (v *Inventory) title(ctx context.Context, kind string, id int64, load func(context.Context) (media.Title, time.Time, error)) (media.Title, error) {
	stored, err := v.s.store.Title(ctx, kind, id, store.UseInventory)
	if err != nil {
		return media.Title{}, err
	}
	if usable(stored, v.settings) {
		return *stored, nil
	}
	t, at, err := load(ctx)
	if err != nil {
		if stored != nil && !stored.FetchedAt.IsZero() && ctx.Err() == nil {
			return *stored, nil
		}
		return media.Title{}, err
	}
	if t.TMDBID != id {
		return media.Title{}, fmt.Errorf("unexpected answer for %s %d: %w", kind, id, ErrNotFound)
	}
	region := v.settings.TMDB.Region
	if at.IsZero() {
		at = v.s.now()
	} else {
		region = "" // earlier versions did not ask for offers
	}
	v.s.date(&t, v.settings, at)
	t.Region = region
	if err := v.s.store.SaveTitle(ctx, t); err != nil {
		return media.Title{}, err
	}
	saved, err := v.s.store.Title(ctx, kind, id, store.UseInventory)
	if err != nil || saved == nil {
		return media.Title{}, err
	}
	return *saved, nil
}

// Season returns a season with its episodes.
func (v *Inventory) Season(ctx context.Context, seriesID int64, number int) (tmdb.Season, error) {
	sn, err := v.s.store.Season(ctx, seriesID, number)
	if err != nil {
		return tmdb.Season{}, err
	}
	known := sn != nil && !sn.FetchedAt.IsZero()
	if known && sn.Language == language(v.settings) {
		return toSeason(sn), nil
	}
	at := v.s.now()
	var data tmdb.Season
	if cached, ok := v.s.legacy(ctx, v.settings, fmt.Sprintf("/tv/%d/season/%d", seriesID, number), &data); ok {
		at = cached
	} else if data, err = v.api.Season(ctx, seriesID, number); err != nil {
		if known && ctx.Err() == nil {
			return toSeason(sn), nil
		}
		return tmdb.Season{}, err
	}
	if err := v.s.saveSeason(ctx, v.settings, seriesID, number, data, at); err != nil {
		return tmdb.Season{}, err
	}
	sn, err = v.s.store.Season(ctx, seriesID, number)
	if err != nil || sn == nil {
		return tmdb.Season{}, err
	}
	return toSeason(sn), nil
}

// Collection returns a series of movies with its parts.
func (v *Inventory) Collection(ctx context.Context, id int64) (tmdb.Collection, error) {
	c, err := v.s.store.Collection(ctx, id)
	if err == nil {
		err = v.s.store.UseCollection(ctx, id)
	}
	if err != nil {
		return tmdb.Collection{}, err
	}
	if c != nil && c.Language == language(v.settings) {
		return toCollection(c), nil
	}
	at := v.s.now()
	var data tmdb.Collection
	if cached, ok := v.s.legacy(ctx, v.settings, "/collection/"+strconv.FormatInt(id, 10), &data); ok {
		at = cached
	} else if data, err = v.api.Collection(ctx, id); err != nil {
		if c != nil && ctx.Err() == nil {
			return toCollection(c), nil
		}
		return tmdb.Collection{}, err
	}
	if err := v.s.saveCollection(ctx, v.settings, id, data, at); err != nil {
		return tmdb.Collection{}, err
	}
	c, err = v.s.store.Collection(ctx, id)
	if err != nil || c == nil {
		return tmdb.Collection{}, err
	}
	return toCollection(c), nil
}

// SearchMovie looks a movie up by name.
func (v *Inventory) SearchMovie(ctx context.Context, title string, year int) ([]tmdb.MovieSearchResult, error) {
	return v.api.SearchMovie(ctx, title, year)
}

// SearchTV looks a series up by name.
func (v *Inventory) SearchTV(ctx context.Context, name string, year int) ([]tmdb.TVSearchResult, error) {
	return v.api.SearchTV(ctx, name, year)
}
