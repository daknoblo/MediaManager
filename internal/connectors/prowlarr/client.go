// Package prowlarr is a client for the API of Prowlarr: indexers, their limits and
// what they have used, searching, and loading NZB files. The API key only travels in
// a header and only to Prowlarr. Links to NZB files contain credentials of indexers,
// so neither errors nor results repeat them.
package prowlarr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/httpx"
)

// Reasons a request failed.
var (
	// ErrNotConfigured reports a missing address or key.
	ErrNotConfigured = errors.New("no Prowlarr is set up")
	// ErrUnreachable reports that there was no answer.
	ErrUnreachable = errors.New("no answer from Prowlarr")
	// ErrDenied reports a wrong API key.
	ErrDenied = errors.New("the API key is refused by Prowlarr")
	// ErrAnswer reports something that is no answer of Prowlarr.
	ErrAnswer = errors.New("unexpected answer from Prowlarr")
	// ErrSearch reports that no indexer could be asked.
	ErrSearch = errors.New("no indexer could be asked by Prowlarr")
	// ErrLimit reports that an indexer allows no more downloads for now.
	ErrLimit = errors.New("the limit of the indexer is reached")
	// ErrIndexer reports that the indexer did not deliver the file.
	ErrIndexer = errors.New("the indexer did not deliver the file")
	// ErrGone reports that the indexer or the file does not exist any more.
	ErrGone = errors.New("the file is no longer available")
	// ErrFile reports something that is no NZB file.
	ErrFile = errors.New("the indexer delivered no NZB file")
	// ErrPlace reports a link that leads into the own network.
	ErrPlace = errors.New("the link of the indexer leads to an address that is not allowed")
)

const (
	maxAnswer     = 32 << 20
	timeout       = 30 * time.Second
	searchTimeout = 3 * time.Minute
	fileTimeout   = 2 * time.Minute
	maxRedirects  = 5
)

// MaxFile is the size of the largest NZB file that is accepted.
const MaxFile = 64 << 20

// Client talks to one Prowlarr.
type Client struct {
	base *url.URL
	key  string
	http *http.Client
	once *http.Client // for what Prowlarr counts
}

// New creates a client for the given address and API key.
func New(address, key string) *Client {
	c := &Client{key: strings.TrimSpace(key), http: httpx.NewClient(0), once: httpx.NewOnceClient(0)}
	if u, err := url.Parse(strings.TrimRight(strings.TrimSpace(address), "/")); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
		u.RawQuery, u.Fragment, u.User = "", "", nil
		c.base = u
	}
	return c
}

func (c *Client) request(ctx context.Context, path string, q url.Values) (*http.Request, error) {
	if c.base == nil || c.key == "" {
		return nil, ErrNotConfigured
	}
	u := *c.base
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/")+path, ""
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrNotConfigured
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func (c *Client) get(ctx context.Context, limit time.Duration, path string, q url.Values, out any) error {
	return c.read(ctx, c.http, limit, path, q, out)
}

func (c *Client) read(ctx context.Context, by *http.Client, limit time.Duration, path string, q url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := c.request(ctx, path, q)
	if err != nil {
		return err
	}
	resp, err := by.Do(req)
	if err != nil {
		return ErrUnreachable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrDenied
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return ErrUnreachable
	case http.StatusBadRequest:
		return fmt.Errorf("%w: status 400", ErrSearch)
	default:
		return fmt.Errorf("%w: status %d", ErrAnswer, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return ErrUnreachable
	}
	if len(raw) > maxAnswer || json.Unmarshal(raw, out) != nil {
		return ErrAnswer
	}
	return nil
}

// Version checks the connection and returns the version of Prowlarr.
func (c *Client) Version(ctx context.Context) (string, error) {
	var status struct {
		AppName string `json:"appName"`
		Version string `json:"version"`
	}
	if err := c.get(ctx, timeout, "/api/v1/system/status", nil, &status); err != nil {
		return "", err
	}
	if !strings.EqualFold(status.AppName, "Prowlarr") || status.Version == "" {
		return "", ErrAnswer
	}
	return status.Version, nil
}

// Indexer is a usenet indexer set up in Prowlarr.
type Indexer struct {
	ID      int64
	Name    string
	Enabled bool
	Search  bool
	// QueryLimit and GrabLimit are 0 if none is set in Prowlarr.
	QueryLimit int
	GrabLimit  int
	Window     time.Duration // the limits apply to
	// IDs of titles the indexer can look for, such as "imdbid".
	MovieIDs  []string
	SeriesIDs []string
	Seasons   bool // understands numbers of seasons and episodes
	// Host is the address of the indexer itself, as entered in Prowlarr.
	Host string
}

// Indexers returns all usenet indexers.
func (c *Client) Indexers(ctx context.Context) ([]Indexer, error) {
	var answer []struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Protocol     string `json:"protocol"`
		Enable       bool   `json:"enable"`
		Search       bool   `json:"supportsSearch"`
		Capabilities struct {
			Movie []string `json:"movieSearchParams"`
			TV    []string `json:"tvSearchParams"`
		} `json:"capabilities"`
		Fields []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"fields"`
	}
	if err := c.get(ctx, timeout, "/api/v1/indexer", nil, &answer); err != nil {
		return nil, err
	}
	if answer == nil {
		return nil, ErrAnswer
	}
	var out []Indexer
	for _, a := range answer {
		if !strings.EqualFold(a.Protocol, "usenet") {
			continue
		}
		ix := Indexer{ID: a.ID, Name: a.Name, Enabled: a.Enable, Search: a.Search, Window: 24 * time.Hour, MovieIDs: ids(a.Capabilities.Movie), SeriesIDs: ids(a.Capabilities.TV)}
		ix.Seasons = slices.ContainsFunc(a.Capabilities.TV, func(p string) bool { return strings.EqualFold(p, "season") })
		for _, f := range a.Fields {
			name := f.Name[strings.LastIndexByte(f.Name, '.')+1:]
			text := strings.Trim(string(f.Value), `"`)
			switch name {
			case "queryLimit", "grabLimit", "limitsUnit":
				if text == "" || text == "null" {
					continue
				}
				n, err := strconv.Atoi(text)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("%w: limit of an indexer", ErrAnswer)
				}
				switch name {
				case "queryLimit":
					ix.QueryLimit = n
				case "grabLimit":
					ix.GrabLimit = n
				default:
					switch n {
					case 0:
					case 1:
						ix.Window = time.Hour
					default:
						return nil, fmt.Errorf("%w: unit of a limit", ErrAnswer)
					}
				}
			case "baseUrl":
				if u, err := url.Parse(text); err == nil {
					ix.Host = hostPort(u)
				}
			}
		}
		out = append(out, ix)
	}
	return out, nil
}

// ids keeps the parameters that name a title.
func ids(params []string) []string {
	var out []string
	for _, p := range params {
		if p = strings.ToLower(p); p == "imdbid" || p == "tmdbid" || p == "tvdbid" {
			out = append(out, p)
		}
	}
	return out
}

// Usage is what an indexer was asked for, by Prowlarr for all its clients.
type Usage struct {
	Queries int
	Grabs   int
}

// Usage returns the use of all usenet indexers since the given time.
func (c *Client) Usage(ctx context.Context, since, until time.Time) (map[int64]Usage, error) {
	var answer struct {
		Indexers []struct {
			ID      int64 `json:"indexerId"`
			Queries int   `json:"numberOfQueries"`
			RSS     int   `json:"numberOfRssQueries"`
			Grabs   int   `json:"numberOfGrabs"`
		} `json:"indexers"`
	}
	q := url.Values{"protocols": {"usenet"}, "startDate": {since.UTC().Format(time.RFC3339)}, "endDate": {until.UTC().Format(time.RFC3339)}}
	if err := c.get(ctx, timeout, "/api/v1/indexerstats", q, &answer); err != nil {
		return nil, err
	}
	if answer.Indexers == nil {
		return nil, ErrAnswer
	}
	out := map[int64]Usage{}
	for _, ix := range answer.Indexers {
		out[ix.ID] = Usage{Queries: ix.Queries + ix.RSS, Grabs: ix.Grabs}
	}
	return out, nil
}

// Blocks says when indexers that Prowlarr stopped asking because of failures are
// asked again.
func (c *Client) Blocks(ctx context.Context) (map[int64]time.Time, error) {
	var answer []struct {
		ID    int64      `json:"indexerId"`
		Until *time.Time `json:"disabledTill"`
	}
	if err := c.get(ctx, timeout, "/api/v1/indexerstatus", nil, &answer); err != nil {
		return nil, err
	}
	out := map[int64]time.Time{}
	for _, a := range answer {
		if a.Until != nil {
			out[a.ID] = *a.Until
		}
	}
	return out, nil
}

// Warnings counts what Prowlarr itself complains about.
func (c *Client) Warnings(ctx context.Context) (int, error) {
	var answer []struct {
		Type string `json:"type"`
	}
	if err := c.get(ctx, timeout, "/api/v1/health", nil, &answer); err != nil {
		return 0, err
	}
	n := 0
	for _, a := range answer {
		if a.Type == "warning" || a.Type == "error" {
			n++
		}
	}
	return n, nil
}

// Query is one search. With IDs it asks for a title, otherwise for Text.
type Query struct {
	Series   bool
	Indexers []int64
	Text     string
	IMDbID   string
	TMDBID   int64
	TVDBID   int64
	Season   int // -1 for none
	Episode  int // 0 for none
}

var braces = strings.NewReplacer("{", " ", "}", " ")

// term writes a query the way Prowlarr expects it.
func (q Query) term() (kind, term string) {
	var b strings.Builder
	add := func(name, value string) { fmt.Fprintf(&b, "{%s:%s}", name, value) }
	kind = "search"
	if q.IMDbID != "" || q.TMDBID > 0 || q.TVDBID > 0 {
		kind = "movie"
		if q.Series {
			kind = "tvsearch"
		}
		if q.IMDbID != "" {
			add("imdbid", q.IMDbID)
		}
		if q.TMDBID > 0 {
			add("tmdbid", strconv.FormatInt(q.TMDBID, 10))
		}
		if q.TVDBID > 0 {
			add("tvdbid", strconv.FormatInt(q.TVDBID, 10))
		}
		if q.Series && q.Season >= 0 {
			add("season", strconv.Itoa(q.Season))
			if q.Episode > 0 {
				add("episode", strconv.Itoa(q.Episode))
			}
		}
		return kind, b.String()
	}
	return kind, strings.Join(strings.Fields(braces.Replace(q.Text)), " ")
}

// Release is something an indexer offers.
type Release struct {
	GUID      string
	Title     string
	IndexerID int64
	Indexer   string
	Size      int64
	Grabs     int
	Published time.Time
	// Link leads to the file through Prowlarr, without its address and key. It is
	// secret all the same and empty if there is none that can be used.
	Link string
}

// Search asks indexers. An empty list can also mean that something went wrong:
// Prowlarr does not tell the difference.
func (c *Client) Search(ctx context.Context, q Query) ([]Release, error) {
	kind, term := q.term()
	// One page only: every further page would count as another request.
	form := url.Values{"query": {term}, "type": {kind}, "limit": {"100"}}
	category := "2000"
	if q.Series {
		category = "5000"
	}
	form.Set("categories", category)
	for _, id := range q.Indexers {
		form.Add("indexerIds", strconv.FormatInt(id, 10))
	}
	var answer []struct {
		GUID      string    `json:"guid"`
		Title     string    `json:"title"`
		IndexerID int64     `json:"indexerId"`
		Indexer   string    `json:"indexer"`
		Protocol  string    `json:"protocol"`
		Size      int64     `json:"size"`
		Grabs     int       `json:"grabs"`
		Published time.Time `json:"publishDate"`
		Download  string    `json:"downloadUrl"`
	}
	if err := c.read(ctx, c.once, searchTimeout, "/api/v1/search", form, &answer); err != nil {
		return nil, err
	}
	var out []Release
	for _, a := range answer {
		if !strings.EqualFold(a.Protocol, "usenet") || strings.TrimSpace(a.Title) == "" {
			continue
		}
		out = append(out, Release{GUID: a.GUID, Title: strings.TrimSpace(a.Title), IndexerID: a.IndexerID, Indexer: a.Indexer, Size: max(0, a.Size), Grabs: max(0, a.Grabs), Published: a.Published, Link: c.reduce(a.Download)})
	}
	return out, nil
}

var downloadPath = regexp.MustCompile(`^/(?:api/v1/indexer/)?[0-9]+/download$`)

// reduce keeps the part of a link that does not depend on the address of Prowlarr.
// Links to anywhere else are not used.
func (c *Client) reduce(link string) string {
	u, err := url.Parse(link)
	if err != nil || link == "" || len(link) > 16<<10 || u.User != nil || !strings.EqualFold(u.Hostname(), c.base.Hostname()) {
		return ""
	}
	path := strings.TrimPrefix(u.Path, strings.TrimRight(c.base.Path, "/"))
	q := u.Query()
	if !downloadPath.MatchString(path) || q.Get("link") == "" || q.Get("file") == "" {
		return ""
	}
	return path + "?" + url.Values{"link": {q.Get("link")}, "file": {q.Get("file")}}.Encode()
}

func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	if u.Hostname() == "" {
		return ""
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// File loads an NZB file. Prowlarr answers with a redirect to the indexer, which can
// name any address: only public ones are followed, and the one of the indexer as it
// was entered in Prowlarr (trusted). Prowlarr counts every call as a download.
func (c *Client) File(ctx context.Context, link, trusted string) ([]byte, error) {
	path, query, _ := strings.Cut(link, "?")
	q, err := url.ParseQuery(query)
	if err != nil || !downloadPath.MatchString(path) {
		return nil, ErrGone
	}
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	req, err := c.request(ctx, path, q)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	first := *c.once
	first.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := first.Do(req)
	if err != nil {
		return nil, ErrUnreachable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return readFile(resp.Body)
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrDenied
	case http.StatusTooManyRequests:
		return nil, ErrLimit
	case http.StatusNotFound, http.StatusGone, http.StatusBadRequest:
		return nil, ErrGone
	default:
		return nil, ErrIndexer
	}
	target, err := resp.Location()
	if err != nil {
		return nil, ErrIndexer
	}
	if strings.HasSuffix(trusted, ":443") && target.Scheme != "https" && hostPort(target) == trusted {
		return nil, ErrIndexer
	}
	return outside(ctx, target, trusted)
}

// outside loads a file from an indexer without anything that belongs to Prowlarr.
func outside(ctx context.Context, target *url.URL, trusted string) ([]byte, error) {
	client := httpx.NewPublicClient(trusted)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects || (via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https") {
			return ErrIndexer
		}
		req.Header.Del("Referer") // it would hand the key of one server to another
		return nil
	}
	defer client.CloseIdleConnections()
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, ErrPlace
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, ErrIndexer
	}
	req.Header.Set("User-Agent", "MediaManager")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, httpx.ErrPrivate) {
			return nil, ErrPlace
		}
		return nil, ErrIndexer
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return readFile(resp.Body)
	case http.StatusTooManyRequests:
		return nil, ErrLimit
	case http.StatusNotFound, http.StatusGone:
		return nil, ErrGone
	default:
		return nil, ErrIndexer
	}
}
