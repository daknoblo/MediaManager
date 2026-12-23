package tmdb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type cachedBody struct {
	payload string
	expires time.Time
}

type cachedBodies map[string]cachedBody

func (c cachedBodies) Get(_ context.Context, key string) ([]byte, bool, error) {
	body := c[key]
	return []byte(body.payload), time.Now().Before(body.expires), nil
}

func (c cachedBodies) Put(_ context.Context, key string, body []byte, ttl time.Duration) error {
	c[key] = cachedBody{string(body), time.Now().Add(ttl)}
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(r *http.Request, status int, body string, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestInvalidResponsesDoNotReplaceCache(t *testing.T) {
	const key = "/genre/movie/list?language=en-US"
	const previous = `{"genres":[{"id":1,"name":"Previous"}]}`
	for name, body := range map[string]string{
		"html": "<html>", "truncated": `{"id":`, "null": "null",
		"oversized valid prefix": `{}` + strings.Repeat(" ", maxResponseBytes),
	} {
		t.Run(name, func(t *testing.T) {
			cache := cachedBodies{}
			c := New("fixture", "", "", 50).WithCache(cache)
			c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) { return answer(r, http.StatusOK, body), nil })
			if _, err := c.MovieGenres(t.Context()); err == nil || len(cache) != 0 {
				t.Fatal("invalid live response accepted or cached")
			}
			cache[key] = cachedBody{payload: previous} // expired
			got, err := c.MovieGenres(t.Context())
			if err != nil || len(got) != 1 || got[0].Name != "Previous" || cache[key].payload != previous {
				t.Fatalf("an expired response is better than none and must stay: %v, %v", got, err)
			}
		})
	}
}

func TestCachedResponsesExpire(t *testing.T) {
	var calls atomic.Int64
	c := New("fixture", "", "", 50).WithCache(cachedBodies{})
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return answer(r, http.StatusOK, `{"genres":[]}`), nil
	})
	for range 3 {
		if _, err := c.MovieGenres(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("fresh response requested %d times", calls.Load())
	}
	for key, body := range c.cache.(cachedBodies) {
		c.cache.(cachedBodies)[key] = cachedBody{payload: body.payload, expires: time.Now().Add(-time.Second)}
	}
	if _, err := c.MovieGenres(t.Context()); err != nil || calls.Load() != 2 {
		t.Fatalf("expired response not renewed: %d calls, %v", calls.Load(), err)
	}
}

func TestClientsShareOneRateBudget(t *testing.T) {
	a := New("fake-a", "en-US", "US", 1)
	b := New("fake-b", "de-DE", "DE", 1)
	if a.limiter != b.limiter {
		t.Fatal("clients multiplied the configured request budget")
	}
	if a.limiter.Limit() != 1 {
		t.Fatal("shared budget ignored configured rate")
	}
}

func resetPause(t *testing.T) {
	t.Helper()
	clear := func() {
		budget.Lock()
		budget.resume = time.Time{}
		budget.Unlock()
	}
	old := retryBase
	retryBase = time.Millisecond
	clear()
	t.Cleanup(func() { retryBase = old; clear() })
}

func TestTooManyRequestsAreRepeatedAfterThePause(t *testing.T) {
	resetPause(t)
	var calls atomic.Int64
	c := New("fixture", "", "", 50)
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) < 3 {
			return answer(r, http.StatusTooManyRequests, `{}`), nil
		}
		return answer(r, http.StatusOK, `{"id":7,"title":"Seven"}`), nil
	})
	m, err := c.Movie(t.Context(), 7)
	if err != nil || m.Title != "Seven" || calls.Load() != 3 {
		t.Fatalf("got %+v after %d calls, %v", m, calls.Load(), err)
	}

	calls.Store(-100) // refuses for good
	if _, err := c.Movie(t.Context(), 7); !errors.Is(err, ErrRateLimited) || calls.Load() != -100+maxRetries+1 {
		t.Fatalf("endless refusal: %v after %d calls", err, calls.Load()+100)
	}
}

func TestAnnouncedPauseHoldsBackEveryClient(t *testing.T) {
	resetPause(t)
	var calls atomic.Int64
	transport := roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return answer(r, http.StatusTooManyRequests, `{}`, "Retry-After", "600"), nil
	})
	first, second := New("a", "", "", 50), New("b", "", "", 50)
	first.http.Transport, second.http.Transport = transport, transport
	if _, err := first.Movie(t.Context(), 1); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("long pause: %v", err)
	}
	started := time.Now()
	if _, err := second.Movie(t.Context(), 1); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second client during the pause: %v", err)
	}
	if calls.Load() != 1 || time.Since(started) > time.Second {
		t.Fatalf("%d requests although TMDB asked to wait", calls.Load())
	}

	// A visitor does not wait longer than the page can take.
	resetPause(t)
	pause(20 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := second.Movie(ctx, 1); !errors.Is(err, ErrRateLimited) || calls.Load() != 1 {
		t.Fatalf("short deadline during a pause: %v", err)
	}
}

func TestErrorsDoNotNameTitles(t *testing.T) {
	resetPause(t)
	c := New("fixture-key", "", "", 50)
	for name, transport := range map[string]roundTrip{
		"status": func(r *http.Request) (*http.Response, error) {
			return answer(r, http.StatusInternalServerError, ``), nil
		},
		"network": func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") },
		"content": func(r *http.Request) (*http.Response, error) { return answer(r, http.StatusOK, `<html>`), nil },
	} {
		c.http.Transport = transport
		_, err := c.Season(t.Context(), 4711, 2)
		if err == nil || strings.Contains(err.Error(), "4711") || strings.Contains(err.Error(), "fixture-key") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDiscoverSelectsOffersOfTheRegion(t *testing.T) {
	var got *http.Request
	c := New("fixture", "de-DE", "DE", 50)
	c.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		got = r
		return answer(r, http.StatusOK, `{"page":2,"total_pages":900,"total_results":18000,"results":[{"id":1,"name":"One"}]}`), nil
	})
	today := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	page, err := c.Discover(t.Context(), Discover{Series: true, Region: "DE", Providers: []int64{337, 8}, Genre: 18, YearFrom: 2020, YearTo: 2030,
		MinRating: 7.5, ReleasedUntil: today, Sort: SortNewest, Page: 2, SubscriptionOffers: true})
	if err != nil || page.TotalPages != MaxPages || len(page.Results) != 1 {
		t.Fatalf("%+v, %v", page, err)
	}
	q := got.URL.Query()
	for key, want := range map[string]string{
		"with_watch_providers": "8|337", "watch_region": "DE", "with_watch_monetization_types": "flatrate|free|ads", "with_genres": "18",
		"first_air_date.gte": "2020-01-01", "first_air_date.lte": "2026-05-04", "vote_average.gte": "7.5", "vote_count.gte": "50",
		"sort_by": "first_air_date.desc", "page": "2", "language": "de-DE",
	} {
		if q.Get(key) != want {
			t.Errorf("%s = %q, want %q", key, q.Get(key), want)
		}
	}
	if got.URL.Path != "/3/discover/tv" {
		t.Errorf("path %s", got.URL.Path)
	}
}
