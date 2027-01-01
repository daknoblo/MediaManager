package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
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

// How long responses stay fresh. Title details are not cached here; they live in
// the title model with their own lifetimes.
const (
	listTTL     = 24 * time.Hour      // discover, trending, upcoming
	searchTTL   = 7 * 24 * time.Hour  // title searches
	genreTTL    = 30 * 24 * time.Hour // genre names
	maxRetries  = 3                   // repeats after 429 before giving up
	maxPatience = 30 * time.Second    // longest announced pause worth waiting for
)

// retryBase is the first pause after a 429 without a Retry-After header.
var retryBase = time.Second

var budget = struct {
	sync.Mutex
	limiter *rate.Limiter
	resume  time.Time // no request before this time, see pause
}{limiter: rate.NewLimiter(1, 1)}

// pause holds back every client of the process after TMDB asked to slow down.
func pause(d time.Duration) {
	budget.Lock()
	defer budget.Unlock()
	if until := time.Now().Add(d); until.After(budget.resume) {
		budget.resume = until
	}
}

func pausedFor() time.Duration {
	budget.Lock()
	defer budget.Unlock()
	return time.Until(budget.resume)
}

// turn waits for a slot in the shared budget. It fails at once when the caller
// would give up before the pause is over.
func (c *Client) turn(ctx context.Context) error {
	for {
		if err := c.limiter.Wait(ctx); err != nil {
			return err
		}
		wait := pausedFor()
		if wait <= 0 {
			return nil
		}
		if deadline, ok := ctx.Deadline(); wait > maxPatience || (ok && time.Until(deadline) < wait) {
			return ErrRateLimited
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// retryAfter reads the pause TMDB asks for, or doubles a short one.
func retryAfter(h http.Header, attempt int) time.Duration {
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
		return min(time.Duration(seconds)*time.Second, time.Hour)
	}
	if at, err := http.ParseTime(raw); err == nil {
		return max(0, min(time.Until(at), time.Hour))
	}
	backoff := retryBase << attempt
	return backoff + rand.N(backoff/2+1)
}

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

// Cache stores raw TMDB JSON responses keyed by request path+query. Get returns
// no payload for unknown keys and reports whether a known one is still fresh.
type Cache interface {
	Get(ctx context.Context, key string) (payload []byte, fresh bool, err error)
	Put(ctx context.Context, key string, payload []byte, ttl time.Duration) error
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

// get fetches path with query q, decoding the JSON into out. Fresh cached
// responses are used without a request. If a request fails, an expired response
// is better than none.
func (c *Client) get(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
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

	var stale []byte
	cached := c.cache != nil && out != nil && ttl > 0
	if cached {
		payload, fresh, err := c.cache.Get(ctx, key)
		switch {
		case err != nil:
			// Best-effort cache: log and fall back to a live request.
			slog.Default().Debug("tmdb: cache read failed", "error", err)
		case fresh && json.Unmarshal(payload, out) == nil:
			return nil
		default:
			stale = payload
		}
	}

	body, err := c.fetchRaw(ctx, path, q)
	if err != nil {
		if len(stale) > 0 && !errors.Is(err, ErrNotFound) && json.Unmarshal(stale, out) == nil {
			return nil
		}
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("tmdb: decode %s: %w", shape(path), err)
	}
	if cached {
		if err := c.cache.Put(ctx, key, body, ttl); err != nil {
			// A failed write leaves the cache stale; surface it without failing the call.
			slog.Default().Warn("tmdb: cache write failed", "error", err)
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
	for attempt := 0; ; attempt++ {
		if err := c.turn(ctx); err != nil {
			return nil, err
		}
		body, wait, err := c.request(ctx, path, q, attempt)
		if !errors.Is(err, ErrRateLimited) {
			return body, err
		}
		pause(wait)
		if attempt >= maxRetries {
			return nil, err
		}
	}
}

var pathID = regexp.MustCompile(`/[0-9]+`)

// shape replaces identifiers in a path. Errors end up in logs, which must not
// tell what somebody looked at.
func shape(path string) string { return pathID.ReplaceAllString(path, "/{id}") }

// request performs one HTTP GET. After a 429 it also returns the pause to keep.
func (c *Client) request(ctx context.Context, path string, q url.Values, attempt int) ([]byte, time.Duration, error) {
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
		return nil, 0, fmt.Errorf("tmdb: build request: %w", httpx.SanitizeError(err))
	}
	req.Header.Set("Accept", "application/json")
	if c.useBuilt {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// The v3 key travels as a query parameter and Go keeps the full URL in
		// transport errors, which are rendered in the UI — strip it first.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address repeats the path
		}
		return nil, 0, fmt.Errorf("tmdb: request %s: %w", shape(path), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, 0, ErrNotFound
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, retryAfter(resp.Header, attempt), ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		slog.Debug("tmdb: upstream returned an error",
			"status", resp.StatusCode, "body", strings.TrimSpace(string(body)))
		return nil, 0, fmt.Errorf("tmdb: %s returned %d", shape(path), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("tmdb: read %s: %w", shape(path), err)
	}
	if len(body) > maxResponseBytes {
		return nil, 0, fmt.Errorf("tmdb: response too large: %s", shape(path))
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return nil, 0, fmt.Errorf("tmdb: expected JSON object: %s", shape(path))
	}
	return body, 0, nil
}

// ErrNotFound is returned when TMDB responds with HTTP 404.
var ErrNotFound = errors.New("tmdb: not found")

// ErrRateLimited is returned when TMDB keeps refusing requests or the pause it
// asked for is too long to wait for.
var ErrRateLimited = errors.New("tmdb: too many requests, try again later")

// Movie fetches movie details together with providers and release dates, which
// costs no additional request.
func (c *Client) Movie(ctx context.Context, id int64) (Movie, error) {
	var m Movie
	err := c.get(ctx, "/movie/"+strconv.FormatInt(id, 10), url.Values{"append_to_response": {"watch/providers,release_dates"}}, 0, &m)
	return m, err
}

// Collection fetches a collection and its parts.
func (c *Client) Collection(ctx context.Context, id int64) (Collection, error) {
	var col Collection
	err := c.get(ctx, "/collection/"+strconv.FormatInt(id, 10), nil, 0, &col)
	return col, err
}

// TV fetches TV show details, including the list of seasons and providers.
func (c *Client) TV(ctx context.Context, id int64) (TVShow, error) {
	var tv TVShow
	err := c.get(ctx, "/tv/"+strconv.FormatInt(id, 10), url.Values{"append_to_response": {"watch/providers,external_ids"}}, 0, &tv)
	return tv, err
}

// Season fetches a single TV season including its episodes.
func (c *Client) Season(ctx context.Context, tvID int64, seasonNumber int) (Season, error) {
	var s Season
	err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", tvID, seasonNumber), nil, 0, &s)
	return s, err
}

// SearchTitles is deliberately bounded to TMDB's first page (at most 20).
// What people type is not kept.
func (c *Client) SearchTitles(ctx context.Context, kind, query string) ([]MediaResult, error) {
	path := "/search/movie"
	if kind == "Series" {
		path = "/search/tv"
	}
	var response struct {
		Results []MediaResult `json:"results"`
	}
	err := c.get(ctx, path, url.Values{"query": {query}, "page": {"1"}, "include_adult": {"false"}}, 0, &response)
	if len(response.Results) > 20 {
		response.Results = response.Results[:20]
	}
	return response.Results, err
}

const mostPages = 15

// SearchAll is SearchTitles for everything TMDB finds, from one year if it is given. complete is
// false if there is more than mostPages have.
func (c *Client) SearchAll(ctx context.Context, kind, query string, year int) (out []MediaResult, complete bool, err error) {
	path, of := "/search/movie", "primary_release_year"
	if kind == "Series" {
		path, of = "/search/tv", "first_air_date_year"
	}
	for page := 1; page <= mostPages; page++ {
		var response struct {
			Results []MediaResult `json:"results"`
			Pages   int           `json:"total_pages"`
		}
		q := url.Values{"query": {query}, "page": {strconv.Itoa(page)}, "include_adult": {"false"}}
		if year > 0 {
			q.Set(of, strconv.Itoa(year))
		}
		if err := c.get(ctx, path, q, 0, &response); err != nil {
			return nil, false, err
		}
		out = append(out, response.Results...)
		if page >= response.Pages && (response.Pages > 0 || len(response.Results) == 0) {
			return out, true, nil
		}
	}
	return out, false, nil
}

// OtherName is how a title is called somewhere.
type OtherName struct {
	Country string `json:"iso_3166_1"`
	Title   string `json:"title"`
}

// OtherNames returns the alternative titles of a movie or series.
func (c *Client) OtherNames(ctx context.Context, series bool, id int64) ([]OtherName, error) {
	path := "/movie/"
	if series {
		path = "/tv/"
	}
	var response struct {
		Titles  []OtherName `json:"titles"`
		Results []OtherName `json:"results"` // series
	}
	err := c.get(ctx, path+strconv.FormatInt(id, 10)+"/alternative_titles", nil, searchTTL, &response)
	return append(response.Titles, response.Results...), err
}

// SearchAny searches movies and series with one request, at most the first 20 results. People
// are left out. What people type is not kept.
func (c *Client) SearchAny(ctx context.Context, query string) ([]MediaResult, error) {
	var response mediaResponse
	err := c.get(ctx, "/search/multi", url.Values{"query": {query}, "page": {"1"}, "include_adult": {"false"}}, 0, &response)
	out := response.Results[:0]
	for _, r := range response.Results {
		if (r.MediaType == "movie" || r.MediaType == "tv") && len(out) < 20 {
			out = append(out, r)
		}
	}
	return out, err
}

// SearchMovie searches movies by title and optional year (0 to ignore).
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
	if err := c.get(ctx, "/search/movie", q, searchTTL, &resp); err != nil {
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
	if err := c.get(ctx, "/search/tv", q, searchTTL, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// Ping performs a lightweight authenticated request to validate credentials.
func (c *Client) Ping(ctx context.Context) error {
	return c.get(ctx, "/configuration", nil, 0, nil)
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
	if err := c.get(ctx, "/trending/"+kind+"/week", nil, listTTL, &resp); err != nil {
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
	if err := c.get(ctx, fmt.Sprintf("/%s/%d/recommendations", kind, id), nil, listTTL, &resp); err != nil {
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
	if err := c.get(ctx, "/genre/"+kind+"/list", nil, genreTTL, &resp); err != nil {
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
	if err := c.get(ctx, "/movie/upcoming", q, listTTL, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

// OnTheAirTV returns the TV shows airing new episodes over the next week.
func (c *Client) OnTheAirTV(ctx context.Context) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, "/tv/on_the_air", nil, listTTL, &resp); err != nil {
		return nil, err
	}
	return resp.Results, nil
}

func (c *Client) discover(ctx context.Context, kind string, q url.Values) ([]MediaResult, error) {
	var resp mediaResponse
	if err := c.get(ctx, "/discover/"+kind, q, listTTL, &resp); err != nil {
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
