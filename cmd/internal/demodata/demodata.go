// Package demodata has invented people, titles and files, for development, the demo and
// screenshots. Nothing in it exists, and nothing in it may come from a real library.
package demodata

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"time"

	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

const (
	libMovies = "lib-movies"
	libSeries = "lib-series"
)

var seriesTitles = []string{
	"Chronicles of the Deep", "Neon Harbour", "The Quiet Frontier", "Paper Lanterns",
	"Signal Lost", "Harbourlight", "Ashfall", "The Gilded Circuit", "Nightporter",
	"Salt Flats", "Vector Prime", "The Long Thaw", "Copper Sky", "Meridian",
	"Understory", "Glass Cathedral", "Riftwalkers", "The Amber Room",
}

var movieTitles = []string{
	"The Cartographer", "Tidewater", "Midnight in Vienna", "Salt & Static",
	"Der letzte Zug", "Kite Season", "Glasshouse", "Northbound", "Foxglove",
	"The Sixth Harbour", "Anvil", "Pale Horizon", "Rook", "Winterlight",
}

var genreNames = []string{
	"Drama", "Thriller", "Science Fiction", "Comedy", "Crime", "Adventure", "Horror", "Documentary",
}

// Seed fills an empty database. path is that of the database; with mediaDir, the files of the
// media folders are created there as well, empty but with the right size.
func Seed(ctx context.Context, st *store.Store, path, mediaDir string) error {
	rng := rand.New(rand.NewSource(7)) // fixed seed keeps screenshots comparable
	now := time.Now()

	var (
		titles   []media.MediaStat
		findings []media.Finding
		upcoming []media.UpcomingItem
	)

	for i, title := range seriesTitles {
		id := int64(400 + i)
		stat := media.MediaStat{
			Type: media.MediaSeries, Title: title, Year: 2010 + i%14,
			Rating: 6.2 + float64(i%38)/10, Runtime: 42 + i%20,
			Genres:    []string{genreNames[i%len(genreNames)], genreNames[(i+3)%len(genreNames)]},
			LibraryID: libSeries, LibraryName: "Series", TMDBID: id,
			JellyfinID: fmt.Sprintf("s-%d", id), Language: "en", Country: "US",
		}
		seasons := 2 + i%4
		for s := 1; s <= seasons; s++ {
			total := 8 + i%5
			owned := total
			if s == seasons && i%3 == 0 {
				owned = total / 2
			}
			season := media.SeasonStat{
				Number: s, Episodes: owned, Total: total, Rating: 6.5 + float64((i+s)%30)/10,
			}
			for e := 1; e <= total; e++ {
				season.Ratings = append(season.Ratings, media.EpisodeRating{
					Number: e, Title: fmt.Sprintf("Episode %d", e),
					Rating: 6.0 + float64((i+s+e)%40)/10, Minutes: stat.Runtime, Owned: e <= owned,
				})
			}
			stat.Seasons = append(stat.Seasons, season)
			stat.Episodes += owned
			stat.TotalEpisodes += total
			stat.Minutes += owned * stat.Runtime

			if owned < total {
				sn := s
				detail, _ := json.Marshal(map[string]any{
					"seasonNumber": s, "episodeCount": total,
					"missingEpisodes": []int{owned + 1, owned + 2},
					// Recent air dates so the retrospective view has content.
					"airDates": map[string]string{
						strconv.Itoa(owned + 1): now.AddDate(0, 0, -(7 + rng.Intn(60))).Format("2006-01-02"),
						strconv.Itoa(owned + 2): now.AddDate(0, 0, -(1 + rng.Intn(6))).Format("2006-01-02"),
					},
				})
				findings = append(findings, media.Finding{
					Kind: media.KindMissingEpisodes, MediaType: media.MediaSeries,
					LibraryID: libSeries, LibraryName: "Series", Title: title, TMDBID: id,
					JellyfinID: stat.JellyfinID, SeasonNumber: &sn,
					Summary:   fmt.Sprintf("season %d is missing %d episodes", s, total-owned),
					Details:   string(detail),
					CreatedAt: now,
				})
			}
		}
		titles = append(titles, stat)

		// Roughly every other series has an announced season.
		if i%2 == 0 {
			start := now.AddDate(0, 0, 3+rng.Intn(320))
			for e := 1; e <= 4+rng.Intn(6); e++ {
				upcoming = append(upcoming, media.UpcomingItem{
					Kind: media.UpcomingEpisode, MediaType: media.MediaSeries,
					Title: fmt.Sprintf("Episode %d", e), SourceTitle: title,
					SourceTMDBID: id, TMDBID: id, SeasonNumber: seasons + 1, EpisodeNumber: e,
					ReleaseDate: start.AddDate(0, 0, (e-1)*7).Format("2006-01-02"),
					LibraryID:   libSeries, LibraryName: "Series", JellyfinID: stat.JellyfinID,
				})
			}
		}
	}

	for i, title := range movieTitles {
		id := int64(300 + i)
		m := media.MediaStat{
			Type: media.MediaMovie, Title: title, Year: 1998 + i%28,
			Rating: 5.9 + float64(i%40)/10, Runtime: 92 + i%60,
			Genres:    []string{genreNames[(i+2)%len(genreNames)]},
			LibraryID: libMovies, LibraryName: "Movies", TMDBID: id,
			JellyfinID: fmt.Sprintf("m-%d", id), Language: "en", Country: "US",
		}
		if i < 6 {
			m.CollectionID = 900 + int64(i%3)
			m.CollectionName = movieTitles[i%3] + " Collection"
		}
		titles = append(titles, m)
	}

	for c := 0; c < 5; c++ {
		var date string
		if c < 4 { // the last one stays undated, to cover the "date to be announced" bucket
			date = now.AddDate(0, 0, 20+c*70).Format("2006-01-02")
		}
		upcoming = append(upcoming, media.UpcomingItem{
			Kind: media.UpcomingCollectionPart, MediaType: media.MediaMovie,
			Title:        movieTitles[c] + " II",
			SourceTitle:  movieTitles[c] + " Collection",
			SourceTMDBID: 900 + int64(c), TMDBID: 320 + int64(c),
			ReleaseDate: date, LibraryID: libMovies, LibraryName: "Movies",
		})
	}
	collectionDetail, _ := json.Marshal(map[string]any{
		"collectionId": 900, "collectionName": "The Cartographer Collection",
		"missingParts": []map[string]any{
			{
				"tmdbId": 309, "title": "The Cartographer: Northern Light",
				"year": "2008", "rating": 8.5,
				"releaseDate": now.AddDate(0, 0, -34).Format("2006-01-02"),
			},
		},
	})
	findings = append(findings, media.Finding{
		Kind: media.KindMissingCollection, MediaType: media.MediaMovie,
		LibraryID: libMovies, LibraryName: "Movies", Title: "The Cartographer Collection",
		TMDBID: 900, JellyfinID: "m-300", Summary: "collection is missing 1 entry",
		Details: string(collectionDetail), CreatedAt: now,
	})

	// Earlier runs so the growth trend has something to plot.
	for i := 5; i > 0; i-- {
		id, err := st.StartScanRun(ctx)
		if err != nil {
			return err
		}
		if err := st.FinishScanRun(ctx, id, media.StatusSuccess, "", 2,
			len(titles)-i, len(findings)+i, nil, nil, nil); err != nil {
			return err
		}
	}

	runID, err := st.StartScanRun(ctx)
	if err != nil {
		return err
	}
	titles, findings, upcoming, libs, metadata, err := sourceFixtures(ctx, st, path, titles, findings, upcoming)
	if err != nil {
		return err
	}
	if err := st.PublishScan(ctx, runID, findings, libs, titles, upcoming, metadata); err != nil {
		return err
	}

	if err := seedAccounts(ctx, st); err != nil {
		return err
	}
	if err := seedPlanning(ctx, st, titles, upcoming); err != nil {
		return err
	}
	if err := seedPersonal(ctx, st); err != nil {
		return err
	}
	if err := seedFiles(ctx, st, path, mediaDir); err != nil {
		return err
	}

	return nil
}
