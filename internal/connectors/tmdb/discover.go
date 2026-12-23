package tmdb

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Orders of a discover list.
const (
	SortPopular = "popular"
	SortNewest  = "newest"
	SortRating  = "rating"
)

// minVotes keeps titles with a handful of votes out of rating lists.
const minVotes = 50

// Discover selects titles from the offer of streaming services.
type Discover struct {
	Series             bool
	Region             string
	Providers          []int64 // any of them
	Genre              int     // 0 for all
	YearFrom, YearTo   int     // 0 for open
	MinRating          float64
	ReleasedAfter      time.Time // zero for open
	ReleasedUntil      time.Time // zero for open
	Sort               string
	Page               int
	SubscriptionOffers bool // leave out rent and buy
}

// Discover returns one page of titles.
func (c *Client) Discover(ctx context.Context, d Discover) (Page, error) {
	path, date := "/discover/movie", "primary_release_date"
	q := url.Values{"include_adult": {"false"}, "page": {strconv.Itoa(max(1, min(d.Page, MaxPages)))}}
	if d.Series {
		path, date = "/discover/tv", "first_air_date"
	}
	if len(d.Providers) > 0 {
		ids := slices.Clone(d.Providers)
		slices.Sort(ids) // one cache entry per selection, however it was made
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = strconv.FormatInt(id, 10)
		}
		q.Set("with_watch_providers", strings.Join(parts, "|"))
		q.Set("watch_region", d.Region)
		if d.SubscriptionOffers {
			q.Set("with_watch_monetization_types", "flatrate|free|ads")
		}
	}
	if d.Genre > 0 {
		q.Set("with_genres", strconv.Itoa(d.Genre))
	}
	from, until := d.ReleasedAfter, d.ReleasedUntil
	if d.YearFrom > 0 {
		if start := time.Date(d.YearFrom, 1, 1, 0, 0, 0, 0, time.UTC); start.After(from) {
			from = start
		}
	}
	if d.YearTo > 0 {
		if end := time.Date(d.YearTo, 12, 31, 0, 0, 0, 0, time.UTC); until.IsZero() || end.Before(until) {
			until = end
		}
	}
	if !from.IsZero() {
		q.Set(date+".gte", from.Format(time.DateOnly))
	}
	if !until.IsZero() {
		q.Set(date+".lte", until.Format(time.DateOnly))
	}
	if d.MinRating > 0 {
		q.Set("vote_average.gte", strconv.FormatFloat(d.MinRating, 'f', -1, 64))
	}
	switch d.Sort {
	case SortNewest:
		q.Set("sort_by", date+".desc")
	case SortRating:
		q.Set("sort_by", "vote_average.desc")
	default:
		q.Set("sort_by", "popularity.desc")
	}
	if d.Sort == SortRating || d.MinRating > 0 {
		q.Set("vote_count.gte", strconv.Itoa(minVotes))
	}
	var page Page
	if err := c.get(ctx, path, q, listTTL, &page); err != nil {
		return Page{}, err
	}
	page.TotalPages = min(page.TotalPages, MaxPages)
	return page, nil
}

// Providers lists the streaming services TMDB knows for a country.
func (c *Client) Providers(ctx context.Context, series bool, region string) ([]Provider, error) {
	path := "/watch/providers/movie"
	if series {
		path = "/watch/providers/tv"
	}
	var response struct {
		Results []struct {
			Provider
			Priorities map[string]int `json:"display_priorities"`
		} `json:"results"`
	}
	if err := c.get(ctx, path, url.Values{"watch_region": {region}}, 0, &response); err != nil {
		return nil, err
	}
	out := make([]Provider, 0, len(response.Results))
	for _, p := range response.Results {
		if n, ok := p.Priorities[region]; ok {
			p.Priority = n
		}
		out = append(out, p.Provider)
	}
	return out, nil
}
