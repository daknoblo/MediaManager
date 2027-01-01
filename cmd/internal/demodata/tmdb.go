package demodata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// ErrOutside is the answer to every request that would leave this computer.
var ErrOutside = errors.New("demo: nothing outside this computer is asked")

// Offline answers for TMDB with the invented titles, lets requests to this computer through
// and refuses all others, so that a demo can neither show nor give away anything real.
type Offline struct {
	Local  http.RoundTripper
	titles []media.Title
}

// NewOffline reads the invented titles from the database.
func NewOffline(ctx context.Context, st *store.Store) (*Offline, error) {
	list, err := everyTitle(ctx, st)
	return &Offline{Local: http.DefaultTransport, titles: list}, err
}

func everyTitle(ctx context.Context, st *store.Store) ([]media.Title, error) {
	var out []media.Title
	for _, r := range []struct {
		kind     string
		from, to int64
	}{{media.MediaMovie, 300, 330}, {media.MediaSeries, 400, 430}, {media.MediaMovie, 980001, 980010}, {media.MediaSeries, 980001, 980010}, {media.MediaMovie, 981001, 981010}, {media.MediaSeries, 981001, 981010}, {media.MediaMovie, 990001, 990010}} {
		for id := r.from; id < r.to; id++ {
			t, err := st.Title(ctx, r.kind, id, store.UseNone)
			if err != nil {
				return nil, err
			}
			if t != nil && t.Name != "" {
				out = append(out, *t)
			}
		}
	}
	return out, nil
}

// RoundTrip implements http.RoundTripper.
func (o *Offline) RoundTrip(r *http.Request) (*http.Response, error) {
	if ip := net.ParseIP(r.URL.Hostname()); ip != nil && ip.IsLoopback() {
		return o.Local.RoundTrip(r)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if r.URL.Hostname() != "api.themoviedb.org" || r.Method != http.MethodGet {
		return nil, ErrOutside
	}
	status, answer := http.StatusOK, o.answer(strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/3"), "/"), "/"), r.URL.Query().Get("query"))
	if answer == nil {
		status, answer = http.StatusNotFound, map[string]any{"status_message": "unknown"}
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Request: r,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
}

func (o *Offline) answer(path []string, query string) map[string]any {
	kind := media.MediaMovie
	if path[0] == "tv" || len(path) > 1 && path[1] == "tv" || len(path) > 2 && path[2] == "tv" {
		kind = media.MediaSeries
	}
	switch path[0] {
	case "configuration":
		return map[string]any{}
	case "genre":
		var list []map[string]any
		for i, name := range genreNames {
			list = append(list, map[string]any{"id": i + 1, "name": name})
		}
		return map[string]any{"genres": list}
	case "watch":
		var list []map[string]any
		for i, p := range seedProviders {
			list = append(list, map[string]any{"provider_id": p.ID, "provider_name": p.Name, "display_priority": i})
		}
		return map[string]any{"results": list}
	case "search", "trending", "discover":
		if len(path) > 1 && path[1] == "multi" {
			both := o.page(media.MediaMovie, query)["results"].([]map[string]any)
			for _, r := range both {
				r["media_type"] = "movie"
			}
			for _, r := range o.page(media.MediaSeries, query)["results"].([]map[string]any) {
				r["media_type"] = "tv"
				both = append(both, r)
			}
			return map[string]any{"page": 1, "results": both}
		}
		return o.page(kind, query)
	}
	if len(path) < 2 {
		return nil
	}
	id, err := strconv.ParseInt(path[1], 10, 64)
	if err != nil {
		return o.page(kind, "") // lists such as what is coming
	}
	for _, t := range o.titles {
		if t.Kind != kind || t.TMDBID != id {
			continue
		}
		if len(path) == 4 && path[2] == "season" {
			return season(t, path[3])
		}
		if len(path) == 3 && path[2] == "alternative_titles" {
			names := []map[string]any{{"iso_3166_1": "DE", "title": t.Name + ": Der lange Weg"}, {"iso_3166_1": "US", "title": "The " + t.Name + " Story"}}
			return map[string]any{"titles": names}
		}
		return details(t)
	}
	return nil
}

func (o *Offline) page(kind, query string) map[string]any {
	list := []map[string]any{}
	for _, t := range o.titles {
		if t.Kind == kind && strings.Contains(strings.ToLower(t.Name), strings.ToLower(query)) {
			list = append(list, details(t))
		}
	}
	return map[string]any{"page": 1, "total_pages": 1, "total_results": len(list), "results": list}
}

func details(t media.Title) map[string]any {
	d := map[string]any{"id": t.TMDBID, "overview": t.Overview, "vote_average": t.Rating, "vote_count": t.Votes, "poster_path": posterPath(t.Kind, t.TMDBID), "status": t.Status,
		"original_language": "en", "popularity": float64(t.TMDBID % 97)}
	var genres []map[string]any
	var ids []int
	for _, g := range t.Genres {
		genres, ids = append(genres, map[string]any{"id": g.ID, "name": g.Name}), append(ids, g.ID)
	}
	d["genres"], d["genre_ids"] = genres, ids
	if t.Kind == media.MediaMovie {
		d["title"], d["original_title"], d["release_date"], d["runtime"] = t.Name, t.Name, t.ReleaseDate, t.Runtime
		return d
	}
	d["name"], d["original_name"], d["first_air_date"] = t.Name, t.Name, t.ReleaseDate
	d["episode_run_time"], d["external_ids"] = []int{t.Runtime}, map[string]any{"tvdb_id": 70000 + t.TMDBID%10000}
	var seasons []map[string]any
	for _, s := range t.Seasons {
		seasons = append(seasons, map[string]any{"season_number": s.Number, "episode_count": s.EpisodeCount, "name": fmt.Sprintf("Season %d", s.Number)})
	}
	d["seasons"], d["number_of_seasons"] = seasons, len(seasons)
	return d
}

func season(t media.Title, number string) map[string]any {
	for _, s := range t.Seasons {
		if strconv.Itoa(s.Number) != number {
			continue
		}
		var list []map[string]any
		for e := 1; e <= s.EpisodeCount; e++ {
			list = append(list, map[string]any{"season_number": s.Number, "episode_number": e, "name": fmt.Sprintf("Episode %d", e), "air_date": t.ReleaseDate, "runtime": t.Runtime})
		}
		return map[string]any{"season_number": s.Number, "episodes": list}
	}
	return nil
}
