package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// stamp formats times of the title model; the fixed width keeps string
// comparison in line with time order.
func stamp(t time.Time) string { return t.UTC().Format(expiryLayout) }

func stampOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return stamp(t)
}

func parseStamp(v sql.NullString) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	t, _ := time.Parse(expiryLayout, v.String)
	return t
}

// TitleUse says who needs a title. The comparison of the shared inventory is
// recorded apart from personal use, so that maintenance never names titles only
// a single person looked at.
type TitleUse string

const (
	UseInventory TitleUse = "used_at"
	UsePersonal  TitleUse = "viewed_at"
	UseNone      TitleUse = ""
)

const titleColumns = `t.id, t.kind, t.tmdb_id, t.imdb_id, t.tvdb_id, t.name, t.name_original, t.year, t.release_date, t.last_air_date,
    t.status, t.in_production, t.poster, t.overview, t.runtime, t.rating, t.votes, t.genres, t.original_language, t.country,
    COALESCE(t.collection_id, 0), COALESCE(c.name, ''), t.next_episode, t.monitored, t.language, t.region, t.fetched_at, t.expires_at`

const titleFrom = ` FROM titles t LEFT JOIN collections c ON c.tmdb_id = t.collection_id `

// anyTitleColumns are the same for tables that can also refer to a title TMDB does not know.
// Those have negative numbers.
const anyTitleColumns = `COALESCE(t.id, -o.id), COALESCE(t.kind, o.kind), COALESCE(t.tmdb_id, -o.id), COALESCE(t.imdb_id, ''), COALESCE(t.tvdb_id, 0), COALESCE(t.name, o.name), COALESCE(t.name_original, ''),
    COALESCE(t.year, o.year), COALESCE(t.release_date, ''), COALESCE(t.last_air_date, ''), COALESCE(t.status, ''), COALESCE(t.in_production, 0), COALESCE(t.poster, ''), COALESCE(t.overview, ''),
    COALESCE(t.runtime, 0), COALESCE(t.rating, 0), COALESCE(t.votes, 0), COALESCE(t.genres, '[]'), COALESCE(t.original_language, ''), COALESCE(t.country, ''),
    COALESCE(t.collection_id, 0), COALESCE(c.name, ''), t.next_episode, COALESCE(t.monitored, 0), COALESCE(t.language, ''), COALESCE(t.region, ''), t.fetched_at, t.expires_at`

// anyTitleJoin belongs behind a table x with title_id and own_id.
func anyTitleJoin(x string) string {
	return ` LEFT JOIN titles t ON t.id = ` + x + `.title_id LEFT JOIN own_titles o ON o.id = ` + x + `.own_id LEFT JOIN collections c ON c.tmdb_id = t.collection_id `
}

// ofTitle selects the rows of one title, with its kind and number as arguments.
func ofTitle(x string) string {
	return x + `.title_id = (SELECT id FROM titles WHERE kind = ?1 AND tmdb_id = ?2) OR ` + x + `.own_id = (SELECT id FROM own_titles WHERE kind = ?1 AND id = -?2) `
}

func scanTitle(row rowScanner) (media.Title, error) {
	var t media.Title
	var genres string
	var next, fetched, expires sql.NullString
	err := row.Scan(&t.ID, &t.Kind, &t.TMDBID, &t.IMDbID, &t.TVDBID, &t.Name, &t.OriginalName, &t.Year, &t.ReleaseDate, &t.LastAirDate,
		&t.Status, &t.InProduction, &t.Poster, &t.Overview, &t.Runtime, &t.Rating, &t.Votes, &genres, &t.OriginalLanguage, &t.Country,
		&t.CollectionID, &t.CollectionName, &next, &t.Monitored, &t.Language, &t.Region, &fetched, &expires)
	if err != nil {
		return t, err
	}
	t.FetchedAt, t.ExpiresAt = parseStamp(fetched), parseStamp(expires)
	if err := json.Unmarshal([]byte(genres), &t.Genres); err != nil {
		return t, err
	}
	if next.Valid {
		t.NextEpisode = &media.Episode{}
		if err := json.Unmarshal([]byte(next.String), t.NextEpisode); err != nil {
			return t, err
		}
	}
	return t, nil
}

// Title returns a title with its seasons, releases and offers, or nil. Use
// records who needs it, at most once a day.
func (s *Store) Title(ctx context.Context, kind string, id int64, use TitleUse) (*media.Title, error) {
	t, err := scanTitle(s.db.QueryRowContext(ctx, `SELECT `+titleColumns+titleFrom+`WHERE t.kind = ? AND t.tmdb_id = ?`, kind, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read title: %w", err)
	}
	if use != UseNone {
		now := time.Now()
		if _, err := s.db.ExecContext(ctx, `UPDATE titles SET `+string(use)+` = ? WHERE id = ? AND COALESCE(`+string(use)+`, '') < ?`,
			stamp(now), t.ID, stamp(now.Add(-24*time.Hour))); err != nil {
			return nil, fmt.Errorf("store: mark title as used: %w", err)
		}
	}
	if t.Seasons, err = s.seasons(ctx, t.ID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, date FROM title_releases WHERE title_id = ? ORDER BY date`, t.ID)
	if err != nil {
		return nil, fmt.Errorf("store: read releases: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r media.Release
		if err := rows.Scan(&r.Kind, &r.Date); err != nil {
			return nil, fmt.Errorf("store: read releases: %w", err)
		}
		t.Releases = append(t.Releases, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	offers, err := s.db.QueryContext(ctx, `SELECT provider_id, offer FROM title_providers WHERE title_id = ? ORDER BY provider_id, offer`, t.ID)
	if err != nil {
		return nil, fmt.Errorf("store: read offers: %w", err)
	}
	defer offers.Close()
	for offers.Next() {
		var o media.Offer
		if err := offers.Scan(&o.ProviderID, &o.Kind); err != nil {
			return nil, fmt.Errorf("store: read offers: %w", err)
		}
		t.Offers = append(t.Offers, o)
	}
	return &t, offers.Err()
}

const seasonColumns = `id, number, tmdb_id, name, air_date, poster, episode_count, language, fetched_at, expires_at`

// OtherNames returns further names of stored titles by their keys. Whoever asks only looks up
// titles somebody may know about: that one is stored can come from what people do in private.
func (s *Store) OtherNames(ctx context.Context) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, tmdb_id, name, name_original FROM titles WHERE name <> ''`)
	if err != nil {
		return nil, fmt.Errorf("store: read names: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var kind, name, original string
		var id int64
		if err := rows.Scan(&kind, &id, &name, &original); err != nil {
			return nil, fmt.Errorf("store: read names: %w", err)
		}
		list := []string{name}
		if original != "" && original != name {
			list = append(list, original)
		}
		out[media.Key(kind, id)] = list
	}
	return out, rows.Err()
}

// Outlines returns what is stored about many titles by their keys. Seasons only have their
// number and size, releases and offers are left out.
func (s *Store) Outlines(ctx context.Context, wanted []media.Title) (map[string]media.Title, error) {
	ids := make([]int64, 0, len(wanted))
	for _, t := range wanted {
		ids = append(ids, t.TMDBID)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+titleColumns+titleFrom+`WHERE t.kind IN ('movie', 'series') AND t.tmdb_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("store: read titles: %w", err)
	}
	defer rows.Close()
	out, key := map[string]media.Title{}, map[int64]string{}
	var series []int64
	for rows.Next() {
		t, err := scanTitle(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read titles: %w", err)
		}
		if out[t.Key()] = t; t.Kind == media.MediaSeries {
			series, key[t.ID] = append(series, t.ID), t.Key()
		}
	}
	if err := rows.Err(); err != nil || len(series) == 0 {
		return out, err
	}
	if raw, err = json.Marshal(series); err != nil {
		return nil, err
	}
	seasons, err := s.db.QueryContext(ctx, `SELECT title_id, number, episode_count FROM seasons WHERE title_id IN (SELECT value FROM json_each(?)) ORDER BY title_id, number`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("store: read seasons: %w", err)
	}
	defer seasons.Close()
	for seasons.Next() {
		var id int64
		var sn media.Season
		if err := seasons.Scan(&id, &sn.Number, &sn.EpisodeCount); err != nil {
			return nil, fmt.Errorf("store: read seasons: %w", err)
		}
		t := out[key[id]]
		t.Seasons = append(t.Seasons, sn)
		out[key[id]] = t
	}
	return out, seasons.Err()
}

func scanSeason(row rowScanner) (media.Season, error) {
	var sn media.Season
	var fetched, expires sql.NullString
	err := row.Scan(&sn.ID, &sn.Number, &sn.TMDBID, &sn.Name, &sn.AirDate, &sn.Poster, &sn.EpisodeCount, &sn.Language, &fetched, &expires)
	sn.FetchedAt, sn.ExpiresAt = parseStamp(fetched), parseStamp(expires)
	return sn, err
}

func (s *Store) seasons(ctx context.Context, titleID int64) ([]media.Season, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+seasonColumns+` FROM seasons WHERE title_id = ? ORDER BY position, number`, titleID)
	if err != nil {
		return nil, fmt.Errorf("store: read seasons: %w", err)
	}
	defer rows.Close()
	var out []media.Season
	for rows.Next() {
		sn, err := scanSeason(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read seasons: %w", err)
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

// Season returns one season with its episodes, or nil if the series does not
// list it.
func (s *Store) Season(ctx context.Context, seriesID int64, number int) (*media.Season, error) {
	sn, err := scanSeason(s.db.QueryRowContext(ctx, `SELECT `+seasonColumns+` FROM seasons
        WHERE number = ? AND title_id = (SELECT id FROM titles WHERE kind = 'series' AND tmdb_id = ?)`, number, seriesID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read season: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT number, tmdb_id, name, air_date, runtime, rating FROM episodes WHERE season_id = ? ORDER BY position`, sn.ID)
	if err != nil {
		return nil, fmt.Errorf("store: read episodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		ep := media.Episode{Season: number}
		if err := rows.Scan(&ep.Number, &ep.TMDBID, &ep.Name, &ep.AirDate, &ep.Runtime, &ep.Rating); err != nil {
			return nil, fmt.Errorf("store: read episodes: %w", err)
		}
		sn.Episodes = append(sn.Episodes, ep)
	}
	return &sn, rows.Err()
}

// upsertTitle writes the part of a title that lists also know and returns its
// row. Details of an existing row stay.
func upsertTitle(ctx context.Context, q querier, t media.Title) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `
        INSERT INTO titles(kind, tmdb_id, name, year, release_date, poster, overview, rating) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(kind, tmdb_id) DO UPDATE SET name = excluded.name, year = excluded.year, release_date = excluded.release_date,
            poster = excluded.poster, overview = excluded.overview, rating = excluded.rating
        RETURNING id`, t.Kind, t.TMDBID, t.Name, t.Year, t.ReleaseDate, t.Poster, t.Overview, t.Rating).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("store: save title: %w", err)
	}
	return id, nil
}

// Nameless is the name of a title of which only the number is known until TMDB is asked.
func Nameless(id int64) string { return "TMDB " + strconv.FormatInt(id, 10) }

// ensureTitle returns the row of a title and creates a placeholder if needed. A
// title that is already known keeps what is stored about it.
func ensureTitle(ctx context.Context, q querier, t media.Title) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM titles WHERE kind = ? AND tmdb_id = ? AND name <> '' AND (name <> ? OR ? = name)`, t.Kind, t.TMDBID, Nameless(t.TMDBID), t.Name).Scan(&id)
	if err == sql.ErrNoRows {
		return upsertTitle(ctx, q, t)
	}
	if err != nil {
		return 0, fmt.Errorf("store: find title: %w", err)
	}
	return id, nil
}

// anyTitle returns the row of a title for a table that can refer to both kinds. One of the two
// is nil.
func anyTitle(ctx context.Context, q querier, t media.Title) (title, own any, err error) {
	if !media.Own(t.TMDBID) {
		id, err := ensureTitle(ctx, q, t)
		return id, nil, err
	}
	var linked sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT title_id FROM own_titles WHERE id = ?`, -t.TMDBID).Scan(&linked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil, domain.ErrNotFound
	case err != nil:
		return nil, nil, fmt.Errorf("store: find title: %w", err)
	case linked.Valid:
		return linked.Int64, nil, nil // it turned out to be this one in the meantime
	}
	return nil, -t.TMDBID, nil
}

// SaveTitle replaces everything known about a title except its episodes.
func (s *Store) SaveTitle(ctx context.Context, t media.Title) error {
	genres := t.Genres
	if genres == nil {
		genres = []media.Genre{}
	}
	genreJSON, err := json.Marshal(genres)
	if err != nil {
		return err
	}
	var next any
	if t.NextEpisode != nil {
		b, err := json.Marshal(t.NextEpisode)
		if err != nil {
			return err
		}
		next = string(b)
	}
	return s.tx(ctx, func(q querier) error {
		var collection any
		if t.CollectionID > 0 {
			if _, err := q.ExecContext(ctx, `INSERT INTO collections(tmdb_id, name) VALUES(?, ?) ON CONFLICT(tmdb_id) DO UPDATE SET name = excluded.name`,
				t.CollectionID, t.CollectionName); err != nil {
				return fmt.Errorf("store: save collection of title: %w", err)
			}
			collection = t.CollectionID
		}
		id, err := upsertTitle(ctx, q, t)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
            UPDATE titles SET imdb_id = ?, tvdb_id = ?, name_original = ?, last_air_date = ?, status = ?, in_production = ?, runtime = ?, votes = ?,
                genres = ?, original_language = ?, country = ?, collection_id = ?, next_episode = ?, language = ?, region = ?,
                fetched_at = ?, expires_at = ?, attempted_at = NULL WHERE id = ?`,
			t.IMDbID, t.TVDBID, t.OriginalName, t.LastAirDate, t.Status, t.InProduction, t.Runtime, t.Votes, string(genreJSON), t.OriginalLanguage,
			t.Country, collection, next, t.Language, t.Region, stampOrNull(t.FetchedAt), stampOrNull(t.ExpiresAt), id); err != nil {
			return fmt.Errorf("store: save title details: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM title_releases WHERE title_id = ?; DELETE FROM title_providers WHERE title_id = ?`, id, id); err != nil {
			return fmt.Errorf("store: replace offers: %w", err)
		}
		for _, r := range t.Releases {
			if _, err := q.ExecContext(ctx, `INSERT INTO title_releases(title_id, kind, date) VALUES(?, ?, ?) ON CONFLICT DO NOTHING`, id, r.Kind, r.Date); err != nil {
				return fmt.Errorf("store: save release: %w", err)
			}
		}
		for _, o := range t.Offers {
			if _, err := q.ExecContext(ctx, `INSERT INTO title_providers(title_id, provider_id, offer) VALUES(?, ?, ?) ON CONFLICT DO NOTHING`, id, o.ProviderID, o.Kind); err != nil {
				return fmt.Errorf("store: save offer: %w", err)
			}
		}
		numbers := make([]any, 0, len(t.Seasons)+1)
		numbers = append(numbers, id)
		for i, sn := range t.Seasons {
			numbers = append(numbers, sn.Number)
			// A changed number of episodes makes the stored episodes outdated.
			if _, err := q.ExecContext(ctx, `
                INSERT INTO seasons(title_id, number, tmdb_id, name, air_date, poster, episode_count, position) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(title_id, number) DO UPDATE SET tmdb_id = excluded.tmdb_id, name = excluded.name, air_date = excluded.air_date,
                    poster = excluded.poster, position = excluded.position, episode_count = excluded.episode_count,
                    expires_at = CASE WHEN fetched_at IS NOT NULL AND episode_count <> excluded.episode_count THEN ? ELSE expires_at END`,
				id, sn.Number, sn.TMDBID, sn.Name, sn.AirDate, sn.Poster, sn.EpisodeCount, i, stamp(time.Now())); err != nil {
				return fmt.Errorf("store: save season: %w", err)
			}
		}
		query := `DELETE FROM seasons WHERE title_id = ?`
		if len(t.Seasons) > 0 {
			query += ` AND number NOT IN (?` + strings.Repeat(",?", len(t.Seasons)-1) + `)`
		}
		if _, err := q.ExecContext(ctx, query, numbers...); err != nil {
			return fmt.Errorf("store: drop removed seasons: %w", err)
		}
		return nil
	})
}

// SaveSeason replaces the episodes of a season.
func (s *Store) SaveSeason(ctx context.Context, seriesID int64, sn media.Season) error {
	return s.tx(ctx, func(q querier) error {
		var id int64
		err := q.QueryRowContext(ctx, `
            INSERT INTO seasons(title_id, number, language, fetched_at, expires_at)
            SELECT id, ?, ?, ?, ? FROM titles WHERE kind = 'series' AND tmdb_id = ?
            ON CONFLICT(title_id, number) DO UPDATE SET language = excluded.language, fetched_at = excluded.fetched_at,
                expires_at = excluded.expires_at, attempted_at = NULL
            RETURNING id`, sn.Number, sn.Language, stampOrNull(sn.FetchedAt), stampOrNull(sn.ExpiresAt), seriesID).Scan(&id)
		if err != nil {
			return fmt.Errorf("store: save season: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM episodes WHERE season_id = ?`, id); err != nil {
			return fmt.Errorf("store: replace episodes: %w", err)
		}
		for i, ep := range sn.Episodes {
			if _, err := q.ExecContext(ctx, `
                INSERT INTO episodes(season_id, number, tmdb_id, name, air_date, runtime, rating, position) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(season_id, number) DO NOTHING`,
				id, ep.Number, ep.TMDBID, ep.Name, ep.AirDate, ep.Runtime, ep.Rating, i); err != nil {
				return fmt.Errorf("store: save episode: %w", err)
			}
		}
		return nil
	})
}

// Collection returns a series of movies with its parts, or nil if it was never
// loaded.
func (s *Store) Collection(ctx context.Context, id int64) (*media.Collection, error) {
	c := media.Collection{TMDBID: id}
	var fetched, expires sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT name, poster, language, fetched_at, expires_at FROM collections WHERE tmdb_id = ? AND fetched_at IS NOT NULL`, id).
		Scan(&c.Name, &c.Poster, &c.Language, &fetched, &expires)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read collection: %w", err)
	}
	c.FetchedAt, c.ExpiresAt = parseStamp(fetched), parseStamp(expires)
	rows, err := s.db.QueryContext(ctx, `SELECT `+titleColumns+titleFrom+`JOIN collection_parts p ON p.title_id = t.id WHERE p.collection_id = ? ORDER BY p.position`, id)
	if err != nil {
		return nil, fmt.Errorf("store: read collection parts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTitle(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read collection parts: %w", err)
		}
		c.Parts = append(c.Parts, t)
	}
	return &c, rows.Err()
}

// UseCollection notes that the shared inventory needs a collection, at most once
// a day.
func (s *Store) UseCollection(ctx context.Context, id int64) error {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, `UPDATE collections SET used_at = ? WHERE tmdb_id = ? AND COALESCE(used_at, '') < ?`,
		stamp(now), id, stamp(now.Add(-24*time.Hour))); err != nil {
		return fmt.Errorf("store: mark collection as used: %w", err)
	}
	return nil
}

// SaveCollection replaces a collection and its list of parts.
func (s *Store) SaveCollection(ctx context.Context, c media.Collection) error {
	return s.tx(ctx, func(q querier) error {
		if _, err := q.ExecContext(ctx, `
            INSERT INTO collections(tmdb_id, name, poster, language, fetched_at, expires_at, used_at) VALUES(?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(tmdb_id) DO UPDATE SET name = excluded.name, poster = excluded.poster, language = excluded.language,
                fetched_at = excluded.fetched_at, expires_at = excluded.expires_at, attempted_at = NULL`,
			c.TMDBID, c.Name, c.Poster, c.Language, stampOrNull(c.FetchedAt), stampOrNull(c.ExpiresAt), stamp(time.Now())); err != nil {
			return fmt.Errorf("store: save collection: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM collection_parts WHERE collection_id = ?`, c.TMDBID); err != nil {
			return fmt.Errorf("store: replace collection parts: %w", err)
		}
		for i, part := range c.Parts {
			id, err := upsertTitle(ctx, q, part)
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO collection_parts(collection_id, title_id, position) VALUES(?, ?, ?) ON CONFLICT DO NOTHING`, c.TMDBID, id, i); err != nil {
				return fmt.Errorf("store: save collection part: %w", err)
			}
		}
		return nil
	})
}

// DueKind names what has to be refreshed.
type DueKind string

const (
	DueTitle      DueKind = "title"
	DueSeason     DueKind = "season"
	DueCollection DueKind = "collection"
)

// Due is one entry of the title model that should be requested again.
type Due struct {
	Kind   DueKind
	Media  string // MediaMovie or MediaSeries
	TMDBID int64
	Season int
	Name   string
	// Shared is set when the title belongs to the shared inventory. Others are
	// only used by individual people and must not be named in logs.
	Shared bool
}

// personal selects titles that belong to somebody: on a list, in a history, rated,
// wished for, searched for or downloaded.
const personal = `(EXISTS (SELECT 1 FROM user_titles u WHERE u.title_id = t.id) OR EXISTS (SELECT 1 FROM watch_events e WHERE e.title_id = t.id)
    OR EXISTS (SELECT 1 FROM import_titles m WHERE m.title_id = t.id) OR EXISTS (SELECT 1 FROM user_ratings r WHERE r.title_id = t.id)
    OR EXISTS (SELECT 1 FROM wishes w WHERE w.title_id = t.id) OR EXISTS (SELECT 1 FROM downloads d WHERE d.title_id = t.id)
    OR EXISTS (SELECT 1 FROM searches q WHERE q.title_id = t.id))`

// onDisk selects titles with files in the media folders. Which titles these are can
// be confidential, so they do not count as shared.
const onDisk = `(EXISTS (SELECT 1 FROM files f WHERE f.title_id = t.id) OR EXISTS (SELECT 1 FROM own_titles o WHERE o.title_id = t.id))`

// maintained selects titles kept current in the background: the inventory, the
// shared virtual collection, titles with files and personal titles. inUse adds recently opened
// pages; those are renewed when somebody opens them again.
const (
	maintained = `(t.monitored = 1 OR COALESCE(t.used_at, '') >= ?1 OR ` + onDisk + ` OR ` + personal + `)`
	inUse      = `(` + maintained + ` OR COALESCE(t.viewed_at, '') >= ?1)`
)

const modelEntries = `
    SELECT 'title' AS entry, t.kind AS kind, t.tmdb_id AS tmdb_id, 0 AS season, t.name AS name,
        t.monitored = 1 OR COALESCE(t.used_at, '') >= ?1 AS shared, COALESCE(t.expires_at, '') AS expires, COALESCE(t.attempted_at, '') AS attempted
    FROM titles t WHERE ` + maintained + ` AND (t.fetched_at IS NOT NULL OR t.monitored = 1 OR ` + onDisk + ` OR ` + personal + `)
    UNION ALL
    SELECT 'season', 'series', t.tmdb_id, s.number, t.name, t.monitored = 1 OR COALESCE(t.used_at, '') >= ?1,
        COALESCE(s.expires_at, ''), COALESCE(s.attempted_at, '')
    FROM seasons s JOIN titles t ON t.id = s.title_id WHERE s.fetched_at IS NOT NULL AND ` + maintained + `
    UNION ALL
    SELECT 'collection', 'movie', c.tmdb_id, 0, c.name, 1, COALESCE(c.expires_at, ''), COALESCE(c.attempted_at, '')
    FROM collections c WHERE c.fetched_at IS NOT NULL AND COALESCE(c.used_at, '') >= ?1`

// ModelEntries counts the entries of the title model that are kept current, and
// how many of them belong to the shared inventory. Only the latter may be shown.
func (s *Store) ModelEntries(ctx context.Context, usedSince time.Time) (all, shared int, err error) {
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(shared), 0) FROM (`+modelEntries+`)`, stamp(usedSince)).Scan(&all, &shared); err != nil {
		return 0, 0, fmt.Errorf("store: count titles: %w", err)
	}
	return all, shared, nil
}

// DueEntries returns up to limit entries, longest overdue first. With all set it
// also returns entries that are still fresh. A failed attempt moves an entry
// back and rests it until retry.
func (s *Store) DueEntries(ctx context.Context, usedSince, now, retry time.Time, limit int, all bool) ([]Due, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entry, kind, tmdb_id, season, name, shared FROM (`+modelEntries+`)
        WHERE ?2 OR (expires <= ?3 AND attempted <= ?4)
        ORDER BY max(expires, attempted), entry, tmdb_id, season LIMIT ?5`, stamp(usedSince), all, stamp(now), stamp(retry), limit)
	if err != nil {
		return nil, fmt.Errorf("store: find outdated titles: %w", err)
	}
	defer rows.Close()
	var out []Due
	for rows.Next() {
		var d Due
		if err := rows.Scan(&d.Kind, &d.Media, &d.TMDBID, &d.Season, &d.Name, &d.Shared); err != nil {
			return nil, fmt.Errorf("store: find outdated titles: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ForeignTitles returns titles people planned, watched or wished for and those of
// the virtual collection whose offers belong to another region.
func (s *Store) ForeignTitles(ctx context.Context, region string) ([]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.kind, t.tmdb_id FROM titles t WHERE t.region <> ? AND (t.monitored = 1 OR `+personal+`) ORDER BY t.id`, region)
	if err != nil {
		return nil, fmt.Errorf("store: find titles of another region: %w", err)
	}
	defer rows.Close()
	var out []media.Title
	for rows.Next() {
		var t media.Title
		if err := rows.Scan(&t.Kind, &t.TMDBID); err != nil {
			return nil, fmt.Errorf("store: find titles of another region: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RefreshFailed notes a failed attempt without touching what is stored.
func (s *Store) RefreshFailed(ctx context.Context, d Due) error {
	now := stamp(time.Now())
	var err error
	switch d.Kind {
	case DueCollection:
		_, err = s.db.ExecContext(ctx, `UPDATE collections SET attempted_at = ? WHERE tmdb_id = ?`, now, d.TMDBID)
	case DueSeason:
		_, err = s.db.ExecContext(ctx, `UPDATE seasons SET attempted_at = ? WHERE number = ?
            AND title_id = (SELECT id FROM titles WHERE kind = 'series' AND tmdb_id = ?)`, now, d.Season, d.TMDBID)
	default:
		_, err = s.db.ExecContext(ctx, `UPDATE titles SET attempted_at = ? WHERE kind = ? AND tmdb_id = ?`, now, d.Media, d.TMDBID)
	}
	return err
}

// TrimViewed deletes titles that were only opened, except for the last keep.
func (s *Store) TrimViewed(ctx context.Context, keep int) error {
	// Nothing was used after this moment, so only other reasons keep a title.
	_, err := s.db.ExecContext(ctx, `DELETE FROM titles WHERE id IN (SELECT t.id FROM titles t
        WHERE t.viewed_at IS NOT NULL AND t.used_at IS NULL AND NOT `+maintained+`
            AND NOT EXISTS (SELECT 1 FROM collection_parts p WHERE p.title_id = t.id)
        ORDER BY t.viewed_at DESC LIMIT -1 OFFSET ?2)`, stamp(time.Now().Add(time.Hour)), keep)
	if err != nil {
		return fmt.Errorf("store: trim opened titles: %w", err)
	}
	return nil
}

// PruneTitles deletes titles nobody has needed since cutoff.
func (s *Store) PruneTitles(ctx context.Context, cutoff time.Time) (int64, error) {
	var removed int64
	err := s.tx(ctx, func(q querier) error {
		at := stamp(cutoff)
		res, err := q.ExecContext(ctx, `DELETE FROM titles AS t WHERE NOT `+inUse+` AND COALESCE(t.fetched_at, '') < ?1
            AND NOT EXISTS (SELECT 1 FROM collection_parts p JOIN collections c ON c.tmdb_id = p.collection_id
                WHERE p.title_id = t.id AND COALESCE(c.used_at, '') >= ?1)`, at)
		if err != nil {
			return fmt.Errorf("store: prune titles: %w", err)
		}
		removed, _ = res.RowsAffected()
		_, err = q.ExecContext(ctx, `DELETE FROM collections WHERE COALESCE(used_at, '') < ?1
            AND NOT EXISTS (SELECT 1 FROM titles t WHERE t.collection_id = collections.tmdb_id)`, at)
		return err
	})
	return removed, err
}
