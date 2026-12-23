package titles

import (
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/media"
)

func year(date string) int {
	if d := trimDate(date); len(d) >= 4 {
		n, _ := strconv.Atoi(d[:4])
		return n
	}
	return 0
}

func genres(in []tmdb.Genre) []media.Genre {
	out := make([]media.Genre, 0, len(in))
	for _, g := range in {
		out = append(out, media.Genre(g))
	}
	return out
}

// Offers returns who has a title in one region.
func Offers(in tmdb.Offers, region string) []media.Offer {
	r, ok := in.Results[region]
	if !ok {
		return nil
	}
	var out []media.Offer
	for _, group := range []struct {
		kind      string
		providers []tmdb.Provider
	}{
		{media.OfferFlatrate, r.Flatrate}, {media.OfferFree, r.Free}, {media.OfferAds, r.Ads},
		{media.OfferRent, r.Rent}, {media.OfferBuy, r.Buy},
	} {
		for _, p := range group.providers {
			if p.ID > 0 {
				out = append(out, media.Offer{ProviderID: p.ID, Kind: group.kind})
			}
		}
	}
	return out
}

func releases(in tmdb.Releases, region string) []media.Release {
	first := map[string]string{}
	for _, country := range in.Results {
		if country.Region != region {
			continue
		}
		for _, d := range country.Dates {
			kind := ""
			switch d.Type {
			case tmdb.ReleaseTheatricalLimited, tmdb.ReleaseTheatrical:
				kind = media.ReleaseCinema
			case tmdb.ReleaseDigital:
				kind = media.ReleaseDigital
			case tmdb.ReleasePhysical:
				kind = media.ReleasePhysical
			}
			date, _, _ := strings.Cut(d.Date, "T")
			if kind == "" || date == "" {
				continue
			}
			if known, ok := first[kind]; !ok || date < known {
				first[kind] = date
			}
		}
	}
	var out []media.Release
	for _, kind := range []string{media.ReleaseCinema, media.ReleaseDigital, media.ReleasePhysical} {
		if date, ok := first[kind]; ok {
			out = append(out, media.Release{Kind: kind, Date: date})
		}
	}
	return out
}

func fromMovie(m tmdb.Movie, region string) media.Title {
	t := media.Title{
		Kind: media.MediaMovie, TMDBID: m.ID, IMDbID: m.IMDbID, Name: m.Title, OriginalName: m.OriginalTitle,
		Year: year(m.ReleaseDate), ReleaseDate: trimDate(m.ReleaseDate), Status: m.Status, Poster: m.PosterPath, Overview: m.Overview,
		Runtime: m.Runtime, Rating: m.VoteAverage, Votes: m.VoteCount, Genres: genres(m.Genres), OriginalLanguage: m.OriginalLanguage,
		Offers: Offers(m.Providers, region), Releases: releases(m.Releases, region),
	}
	if len(m.ProductionCountries) > 0 {
		t.Country = m.ProductionCountries[0].Code
	}
	if m.BelongsToCollection != nil {
		t.CollectionID, t.CollectionName = m.BelongsToCollection.ID, m.BelongsToCollection.Name
	}
	return t
}

func toMovie(t media.Title) tmdb.Movie {
	m := tmdb.Movie{
		ID: t.TMDBID, IMDbID: t.IMDbID, Title: t.Name, OriginalTitle: t.OriginalName, ReleaseDate: t.ReleaseDate, Status: t.Status,
		PosterPath: t.Poster, Overview: t.Overview, Runtime: t.Runtime, VoteAverage: t.Rating, VoteCount: t.Votes,
		OriginalLanguage: t.OriginalLanguage,
	}
	for _, g := range t.Genres {
		m.Genres = append(m.Genres, tmdb.Genre(g))
	}
	if t.Country != "" {
		m.ProductionCountries = []tmdb.Country{{Code: t.Country}}
	}
	if t.CollectionID > 0 {
		m.BelongsToCollection = &tmdb.CollectionRef{ID: t.CollectionID, Name: t.CollectionName}
	}
	return m
}

func fromEpisode(ep tmdb.Episode, season int) media.Episode {
	return media.Episode{Season: season, Number: ep.EpisodeNumber, TMDBID: ep.ID, Name: ep.Name, AirDate: trimDate(ep.AirDate), Runtime: ep.Runtime, Rating: ep.VoteAverage}
}

func toEpisode(ep media.Episode) tmdb.Episode {
	return tmdb.Episode{ID: ep.TMDBID, SeasonNumber: ep.Season, EpisodeNumber: ep.Number, Name: ep.Name, AirDate: ep.AirDate, Runtime: ep.Runtime, VoteAverage: ep.Rating}
}

func fromSeries(tv tmdb.TVShow, region string) media.Title {
	t := media.Title{
		Kind: media.MediaSeries, TMDBID: tv.ID, IMDbID: tv.ExternalIDs.IMDbID, TVDBID: tv.ExternalIDs.TVDBID, Name: tv.Name, OriginalName: tv.OriginalName,
		Year: year(tv.FirstAirDate), ReleaseDate: trimDate(tv.FirstAirDate), LastAirDate: trimDate(tv.LastAirDate), Status: tv.Status,
		InProduction: tv.InProduction, Poster: tv.PosterPath, Overview: tv.Overview, Runtime: average(tv.EpisodeRunTime),
		Rating: tv.VoteAverage, Votes: tv.VoteCount, Genres: genres(tv.Genres), OriginalLanguage: tv.OriginalLanguage,
		Offers: Offers(tv.Providers, region),
	}
	if len(tv.OriginCountry) > 0 {
		t.Country = tv.OriginCountry[0]
	}
	if next := tv.NextEpisodeToAir; next != nil {
		ep := fromEpisode(*next, next.SeasonNumber)
		t.NextEpisode = &ep
	}
	for _, sn := range tv.Seasons {
		t.Seasons = append(t.Seasons, media.Season{Number: sn.SeasonNumber, TMDBID: sn.ID, Name: sn.Name, AirDate: trimDate(sn.AirDate), Poster: sn.PosterPath, EpisodeCount: sn.EpisodeCount})
	}
	return t
}

func toSeries(t media.Title) tmdb.TVShow {
	tv := tmdb.TVShow{
		ID: t.TMDBID, Name: t.Name, OriginalName: t.OriginalName, FirstAirDate: t.ReleaseDate, LastAirDate: t.LastAirDate, Status: t.Status,
		InProduction: t.InProduction, PosterPath: t.Poster, Overview: t.Overview, VoteAverage: t.Rating, VoteCount: t.Votes,
		OriginalLanguage: t.OriginalLanguage,
	}
	tv.ExternalIDs.IMDbID, tv.ExternalIDs.TVDBID = t.IMDbID, t.TVDBID
	if t.Runtime > 0 {
		tv.EpisodeRunTime = []int{t.Runtime}
	}
	if t.Country != "" {
		tv.OriginCountry = []string{t.Country}
	}
	for _, g := range t.Genres {
		tv.Genres = append(tv.Genres, tmdb.Genre(g))
	}
	if t.NextEpisode != nil {
		ep := toEpisode(*t.NextEpisode)
		tv.NextEpisodeToAir = &ep
	}
	for _, sn := range t.Seasons {
		tv.Seasons = append(tv.Seasons, tmdb.SeasonSummary{ID: sn.TMDBID, SeasonNumber: sn.Number, EpisodeCount: sn.EpisodeCount, Name: sn.Name, AirDate: sn.AirDate, PosterPath: sn.Poster})
		if sn.Number > 0 {
			tv.NumberOfSeasons++
			tv.NumberOfEpisodes += sn.EpisodeCount
		}
	}
	return tv
}

func fromSeason(data tmdb.Season, number int) media.Season {
	sn := media.Season{Number: number}
	for _, ep := range data.Episodes {
		sn.Episodes = append(sn.Episodes, fromEpisode(ep, number))
	}
	return sn
}

func toSeason(sn *media.Season) tmdb.Season {
	out := tmdb.Season{SeasonNumber: sn.Number}
	for _, ep := range sn.Episodes {
		out.Episodes = append(out.Episodes, toEpisode(ep))
	}
	return out
}

func fromCollection(data tmdb.Collection) media.Collection {
	c := media.Collection{Name: data.Name, Poster: data.PosterPath}
	for _, p := range data.Parts {
		if p.ID <= 0 {
			continue
		}
		c.Parts = append(c.Parts, media.Title{Kind: media.MediaMovie, TMDBID: p.ID, Name: p.Title, Year: year(p.ReleaseDate),
			ReleaseDate: trimDate(p.ReleaseDate), Poster: p.PosterPath, Overview: p.Overview, Rating: p.VoteAverage})
	}
	return c
}

func toCollection(c *media.Collection) tmdb.Collection {
	out := tmdb.Collection{ID: c.TMDBID, Name: c.Name, PosterPath: c.Poster}
	for _, p := range c.Parts {
		out.Parts = append(out.Parts, tmdb.CollectionPart{ID: p.TMDBID, Title: p.Name, ReleaseDate: p.ReleaseDate, VoteAverage: p.Rating, PosterPath: p.Poster, Overview: p.Overview})
	}
	return out
}

func average(xs []int) int {
	sum, n := 0, 0
	for _, x := range xs {
		if x > 0 {
			sum += x
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / n
}
