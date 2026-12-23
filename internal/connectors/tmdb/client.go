package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/httpx"
)

const baseURL = "https://api.themoviedb.org/3"
const maxResponseBytes = 4 << 20

var budget = struct {
	sync.Mutex
	limiter *rate.Limiter
}{limiter: rate.NewLimiter(1, 1)}

// Search, scans, suggestions and refreshes share one process-wide rate budget.
func sharedLimiter(rps float64, burst int) *rate.Limiter {
	budget.Lock()
	defer budget.Unlock()
	budget.limiter.SetLimit(rate.Limit(rps))
	budget.limiter.SetBurst(burst)
	return budget.limiter
}

// Client talks to the TMDB API with a client-side rate limiter.
type Client struct {
	apiKey   string
	useBuilt bool // true when apiKey is a v4 bearer token
	language string
	region   string
	http     *http.Client
	limiter  *rate.Limiter
	cache    Cache
}

// Cache stores raw TMDB JSON responses keyed by request path+query, so repeated
// calls (and re-scans) can be served without hitting the TMDB API.
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, payload []byte) error
}

// New constructs a TMDB client. The rps argument bounds the request rate; a
// value <= 0 falls back to a conservative default.
func New(apiKey, language, region string, rps float64) *Client {
	apiKey = strings.TrimSpace(apiKey)
	if rps <= 0 {
		rps = 4
	}
	burst := int(math.Ceil(rps))
	if burst < 1 {
		burst = 1
	}
	if language == "" {
		language = "en-US"
	}
	return &Client{
		apiKey:   apiKey,
		useBuilt: strings.HasPrefix(apiKey, "eyJ"), // JWT => v4 bearer token
		language: language,
		region:   region,
		http:     httpx.NewClient(20 * time.Second),
		limiter:  sharedLimiter(rps, burst),
	}
}

// WithCache attaches a response cache and returns the client for chaining.
func (c *Client) WithCache(cache Cache) *Client {
	c.cache = cache
	return c
}

// get fetches path with query q, decoding the JSON into out. When a cache is
// configured and out is non-nil, successful responses are served from and
// written to the cache, so repeated calls avoid hitting the TMDB API.
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	activity.FromContext(ctx).Endpoint(path)
	if q == nil {
		q = url.Values{}
	}
	if c.language != "" {
		q.Set("language", c.language)
	}
	key := path
	if enc := q.Encode(); enc != "" {
		key += "?" + enc
	}

	if c.cache != nil && out != nil {
		if payload, ok, err := c.cache.Get(ctx, key); err != nil {
			// Best-effort cache: log and fall back to a live request.
			slog.Default().Debug("tmdb: cache read failed", "key", key, "error", err)
		} else if ok && len(payload) > 0 {
			if err := json.Unmarshal(payload, out); err == nil {
				return nil
			}
			// Corrupt cache entry: fall through and re-fetch.
		}
	}

	body, err := c.fetchRaw(ctx, path, q)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("tmdb: decode %s: %w", path, err)
	}
	if c.cache != nil {
		if err := c.cache.Put(ctx, key, body); err != nil {
			// A failed write leaves the cache stale; surface it without failing the call.
			slog.Default().Warn("tmdb: cache write failed", "key", key, "error", err)
		}
	}
	return nil
}

// fetchRaw performs the rate-limited HTTP GET and returns the raw response body.
// q must already contain the language parameter; the API key is added here.
func (c *Client) fetchRaw(ctx context.Context, path string, q url.Values) ([]byte, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("tmdb: API key not configured")
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	qq := make(url.Values, len(q)+1)
	for k, v := range q {
		qq[k] = v
	}
	if !c.useBuilt {
		qq.Set("api_key", c.apiKey)
	}

	u := baseURL + path + "?" + qq.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		// Also sanitised: a parse failure reports the raw URL, which carries
		// the v3 key. Unreachable today, but the invariant should not depend
		// on how callers build the path.
		return nil, fmt.Errorf("tmdb: build request: %w", httpx.SanitizeError(err))
	}
	req.Header.Set("Accept", "application/json")
	if c.useBuilt {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// The v3 key travels as a query parameter and Go keeps the full URL in
		// transport errors, which are rendered in the UI — strip it first.
		return nil, fmt.Errorf("tmdb: request %s: %w", path, httpx.SanitizeError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		slog.Debug("tmdb: upstream returned an error",
			"path", path, "status", resp.StatusCode, "body", strings.TrimSpace(string(body)))
		return nil, fmt.Errorf("tmdb: %s returned %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("tmdb: read %s: %w", path, err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("tmdb: response too large: %s", path)
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return nil, fmt.Errorf("tmdb: expected JSON object: %s", path)
	}
	return body, nil
}

// RefreshKey re-fetches the cached entry identified by key (path?query) and
// stores the fresh payload. Used by the background refresher.
func (c *Client) RefreshKey(ctx context.Context, key string) error {
	activity.FromContext(ctx).Endpoint(key)
	if c.cache == nil {
		return nil
	}
	path := key
	q := url.Values{}
	if i := strings.IndexByte(key, '?'); i >= 0 {
		path = key[:i]
		if parsed, perr := url.ParseQuery(key[i+1:]); perr == nil {
			q = parsed
		}
	}
	body, err := c.fetchRaw(ctx, path, q)
	if err != nil {
		return err
	}
	return c.cache.Put(ctx, key, body)
}

// ErrNotFound is returned when TMDB responds with HTTP 404.
var ErrNotFound = fmt.Errorf("tmdb: not found")

// Movie fetches movie details, including its collection reference if any.
func (c *Client) Movie(ctx context.Context, id int64) (Movie, error) {
	var m Movie
	err := c.get(ctx, "/movie/"+strconv.FormatInt(id, 10), nil, &m)
	return m, err
}

// Collection fetches a collection and its parts.
func (c *Client) Collection(ctx context.Context, id int64) (Collection, error) {
	var col Collection
	err := c.get(ctx, "/collection/"+strconv.FormatInt(id, 10), nil, &col)
	return col, err
}

// TV fetches TV show details, including the list of seasons.
func (c *Client) TV(ctx context.Context, id int64) (TVShow, error) {
	var tv TVShow
	err := c.get(ctx, "/tv/"+strconv.FormatInt(id, 10), nil, &tv)
	return tv, err
}

// Season fetches a single TV season including its episodes.
func (c *Client) Season(ctx context.Context, tvID int64, seasonNumber int) (Season, error) {
	var s Season
	err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", tvID, seasonNumber), nil, &s)
	return s, err
}

// SearchMovie searches movies by title and optional year (0 to ignore).
// SearchTitles is deliberately bounded to TMDB's first page (at most 20).
func (c *Client) SearchTitles(ctx context.Context, kind, query string) ([]MediaResult, error) {
	path := "/search/movie"
	if kind == "Series" {
		path = "/search/tv"
	}
	var response struct {
		Results []MediaResult `json:"results"`
	}
	err := c.get(ctx, path, url.Values{"query": {query}, "page": {"1"}, "include_adult": {"false"}}, &response)
	if len(response.Results) > 20 {
		response.Results = response.Results[:20]
	}
	return response.Results, err
}

func (c *Client) SearchMovie(ctx context.Context, title string, year int) ([]MovieSearchResult, error) {
	q := url.Values{}
	q.Set("query", title)
	if year > 0 {
		q.Set("year", strconv.Itoa(year))
	}
	if c.region != "" {
		q.Set("region", c.region)
	}
	var resp movieSearchResponse
	if err := c.get(ctx, "/search/movie", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// SearchTV searches TV shows by name and optional first-air year (0 to ignore).
func (c *Client) SearchTV(ctx context.Context, name string, year int) ([]TVSearchResult, error) {
	q := url.Values{}
	q.Set("query", name)
	if year > 0 {
		q.Set("first_air_date_year", strconv.Itoa(year))
	}
	var resp tvSearchResponse
	if err := c.get(ctx, "/search/tv", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// Ping performs a lightweight authenticated request to validate credentials.
func (c *Client) Ping(ctx context.Context) error {
	return c.get(ctx, "/configuration", nil, nil)
}

// TrendingTV returns the trending TV shows for the week.
func (c *Client) TrendingTV(ctx context.Context) ([]MediaResult, error) {
	return c.trending(ctx, "tv")
}

// TrendingMovie returns the trending movies for the week.
func (c *Client) TrendingMovie(ctx context.Context) ([]MediaResult, error) {
	return c.trending(ctx, "movie")
}

func (c *Client) trending(ctx context.Context, kind string) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, "/trending/"+kind+"/week", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// TVRecommendations returns recommended TV shows for the given show.
func (c *Client) TVRecommendations(ctx context.Context, id int64) ([]MediaResult, error) {
	return c.recommendations(ctx, "tv", id)
}

// MovieRecommendations returns recommended movies for the given movie.
func (c *Client) MovieRecommendations(ctx context.Context, id int64) ([]MediaResult, error) {
	return c.recommendations(ctx, "movie", id)
}

func (c *Client) recommendations(ctx context.Context, kind string, id int64) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, fmt.Sprintf("/%s/%d/recommendations", kind, id), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// MovieGenres returns the TMDB movie genre list, used to map the genre names
// recorded during a scan back to the IDs the discover endpoints expect.
func (c *Client) MovieGenres(ctx context.Context) ([]Genre, error) {
	return c.genres(ctx, "movie")
}

// TVGenres returns the TMDB TV genre list.
func (c *Client) TVGenres(ctx context.Context) ([]Genre, error) {
	return c.genres(ctx, "tv")
}

func (c *Client) genres(ctx context.Context, kind string) ([]Genre, error) {
	var resp genreResponse
	if err := c.get(ctx, "/genre/"+kind+"/list", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Genres, nil
}

// DiscoverUpcomingMovies returns popular movies released on or after the given
// date, optionally narrowed to the given genres.
func (c *Client) DiscoverUpcomingMovies(ctx context.Context, genreIDs []int, after time.Time) ([]MediaResult, error) {
	q := discoverQuery(genreIDs)
	q.Set("primary_release_date.gte", weekAnchor(after))
	q.Set("include_adult", "false")
	if c.region != "" {
		q.Set("region", c.region)
	}
	return c.discover(ctx, "movie", q)
}

// DiscoverUpcomingTV returns popular TV shows first airing on or after the
// given date, optionally narrowed to the given genres.
func (c *Client) DiscoverUpcomingTV(ctx context.Context, genreIDs []int, after time.Time) ([]MediaResult, error) {
	q := discoverQuery(genreIDs)
	q.Set("first_air_date.gte", weekAnchor(after))
	return c.discover(ctx, "tv", q)
}

// UpcomingMovies returns the theatrical releases scheduled for the configured
// region.
func (c *Client) UpcomingMovies(ctx context.Context) ([]MediaResult, error) {
	q := url.Values{}
	if c.region != "" {
		q.Set("region", c.region)
	}
	var resp mediaResponse
	if err := c.get(ctx, "/movie/upcoming", q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// OnTheAirTV returns the TV shows airing new episodes over the next week.
func (c *Client) OnTheAirTV(ctx context.Context) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, "/tv/on_the_air", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *Client) discover(ctx context.Context, kind string, q url.Values) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, "/discover/"+kind, q, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func discoverQuery(genreIDs []int) url.Values {
	q := url.Values{}
	q.Set("sort_by", "popularity.desc")
	if len(genreIDs) > 0 {
		ids := make([]string, 0, len(genreIDs))
		for _, id := range genreIDs {
			ids = append(ids, strconv.Itoa(id))
		}
		q.Set("with_genres", strings.Join(ids, "|")) // pipe means OR
	}
	return q
}

// weekAnchor snaps a date to the preceding Monday. The date is part of the
// cache key, so anchoring it keeps the cache from growing by one entry per day.
func weekAnchor(t time.Time) string {
	offset := (int(t.Weekday()) + 6) % 7
	return t.AddDate(0, 0, -offset).Format("2006-01-02")
}
