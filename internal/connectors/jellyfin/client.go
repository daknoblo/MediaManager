package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/httpx"
)

const pageSize = 500

// Client is a Jellyfin API client. Apart from Refresh and Updated it only reads.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// New creates a client for the given base URL and API key.
func New(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:  strings.TrimSpace(apiKey),
		http:    httpx.NewClient(30 * time.Second),
	}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	if c.baseURL == "" {
		return fmt.Errorf("jellyfin: base URL not configured")
	}
	if c.apiKey == "" {
		return fmt.Errorf("jellyfin: API key not configured")
	}
	u := c.baseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("jellyfin: build request: %w", err)
	}
	req.Header.Set("X-Emby-Token", c.apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin: request %s: %w", path, httpx.SanitizeError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The body is deliberately not part of the error: the base URL is
		// user-configurable, so echoing it into the UI would turn a failed
		// request into a read oracle for whatever host was addressed.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		slog.Debug("jellyfin: upstream returned an error",
			"path", path, "status", resp.StatusCode, "body", strings.TrimSpace(string(body)))
		return fmt.Errorf("jellyfin: %s returned %d", path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("jellyfin: decode %s: %w", path, err)
	}
	return nil
}

// Refresh asks the server to read its libraries again. Together with Updated it is the only
// request that has an effect there, and only internal/fileops may send them.
func (c *Client) Refresh(ctx context.Context) error {
	return c.post(ctx, "/Library/Refresh", nil)
}

// Update is a file that is different, as the server sees its path.
type Update struct {
	Path string `json:"Path"`
	Kind string `json:"UpdateType"`
}

// Kinds of updates.
const (
	UpdateCreated = "Created"
	UpdateDeleted = "Deleted"
)

// Updated tells the server which files are different, so that it only looks at these.
func (c *Client) Updated(ctx context.Context, list []Update) error {
	return c.post(ctx, "/Library/Media/Updated", map[string]any{"Updates": list})
}

func (c *Client) post(ctx context.Context, path string, in any) error {
	if c.baseURL == "" || c.apiKey == "" {
		return fmt.Errorf("jellyfin: not configured")
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("jellyfin: build request: %w", err)
	}
	req.Header.Set("X-Emby-Token", c.apiKey)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin: request %s: %w", path, httpx.SanitizeError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("jellyfin: %s returned %d", path, resp.StatusCode)
	}
	return nil
}

// SystemInfo verifies connectivity and returns basic server information.
func (c *Client) SystemInfo(ctx context.Context) (SystemInfo, error) {
	var si SystemInfo
	err := c.get(ctx, "/System/Info", nil, &si)
	return si, err
}

// Users lists configured Jellyfin users.
func (c *Client) Users(ctx context.Context) ([]User, error) {
	var users []User
	if err := c.get(ctx, "/Users", nil, &users); err != nil {
		return nil, err
	}
	return users, nil
}

// ResolveUserID resolves the configured user value to a Jellyfin user ID.
// The configured value may be an actual user ID (GUID) or a username; usernames
// are matched case-insensitively. Only an empty configured value selects the
// first available user; an unknown configured user fails closed.
func (c *Client) ResolveUserID(ctx context.Context, configured string) (string, error) {
	configured = strings.TrimSpace(configured)
	users, err := c.Users(ctx)
	if err != nil {
		// If we cannot list users but have a configured value, use it as-is.
		if configured != "" {
			return configured, nil
		}
		return "", err
	}
	if len(users) == 0 {
		if configured != "" {
			return configured, nil
		}
		return "", fmt.Errorf("jellyfin: no users available")
	}
	if configured != "" {
		for _, u := range users {
			if u.ID == configured {
				return u.ID, nil
			}
		}
		for _, u := range users {
			if strings.EqualFold(u.Name, configured) {
				return u.ID, nil
			}
		}
		return "", fmt.Errorf("jellyfin: configured user not found")
	}
	return users[0].ID, nil
}

// Libraries returns the top-level media folders.
func (c *Client) Libraries(ctx context.Context) ([]Library, error) {
	var res itemsResultLibraries
	if err := c.get(ctx, "/Library/MediaFolders", nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// itemsResultLibraries is the envelope for /Library/MediaFolders.
type itemsResultLibraries struct {
	Items []Library `json:"Items"`
}

// ItemsInLibrary returns all movies, series and box sets in a library,
// transparently paging through the result set.
func (c *Client) ItemsInLibrary(ctx context.Context, userID, libraryID string) ([]Item, error) {
	var all []Item
	start := 0
	page := 0
	for {
		page++
		activity.FromContext(ctx).Page(page)
		q := url.Values{}
		q.Set("ParentId", libraryID)
		q.Set("Recursive", "true")
		q.Set("IncludeItemTypes", "Movie,Series,BoxSet")
		q.Set("Fields", "ProviderIds,ProductionYear,Path")
		q.Set("EnableImages", "false")
		q.Set("StartIndex", strconv.Itoa(start))
		q.Set("Limit", strconv.Itoa(pageSize))
		if userID != "" {
			q.Set("userId", userID)
		}
		var res itemsResult
		if err := c.get(ctx, "/Items", q, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		start += len(res.Items)
		if len(res.Items) == 0 && start < res.TotalRecordCount {
			return nil, fmt.Errorf("jellyfin: incomplete library response")
		}
		if len(res.Items) == 0 || start >= res.TotalRecordCount {
			break
		}
	}
	return all, nil
}

// Episodes returns all episodes of a series with their season/episode numbers.
func (c *Client) Episodes(ctx context.Context, userID, seriesID string) ([]Item, error) {
	q := url.Values{}
	q.Set("IsMissing", "false")
	q.Set("Fields", "ProviderIds,Path")
	q.Set("EnableImages", "false")
	if userID != "" {
		q.Set("userId", userID)
	}
	var all []Item
	page := 0
	for start := 0; ; {
		page++
		activity.FromContext(ctx).Page(page)
		q.Set("StartIndex", strconv.Itoa(start))
		q.Set("Limit", strconv.Itoa(pageSize))
		var res itemsResult
		if err := c.get(ctx, "/Shows/"+url.PathEscape(seriesID)+"/Episodes", q, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		start += len(res.Items)
		if len(res.Items) == 0 && start < res.TotalRecordCount {
			return nil, fmt.Errorf("jellyfin: incomplete episode response")
		}
		if len(res.Items) == 0 || start >= res.TotalRecordCount {
			return all, nil
		}
	}
}

// Watched returns the movies and episodes a user has marked as played.
func (c *Client) Watched(ctx context.Context, userID string) ([]Item, error) {
	if userID == "" {
		return nil, fmt.Errorf("jellyfin: no user given")
	}
	q := url.Values{
		"userId": {userID}, "Recursive": {"true"}, "IncludeItemTypes": {"Movie,Episode"}, "IsPlayed": {"true"}, "Fields": {"ProviderIds"},
		"EnableUserData": {"true"}, "EnableImages": {"false"}, "SortBy": {"DateCreated"}, "Limit": {strconv.Itoa(pageSize)},
	}
	var all []Item
	for start := 0; ; {
		q.Set("StartIndex", strconv.Itoa(start))
		var res itemsResult
		if err := c.get(ctx, "/Items", q, &res); err != nil {
			return nil, err
		}
		for _, item := range res.Items {
			if item.UserData.Played {
				all = append(all, item)
			}
		}
		start += len(res.Items)
		if len(res.Items) == 0 && start < res.TotalRecordCount {
			return nil, fmt.Errorf("jellyfin: incomplete list of watched items")
		}
		if len(res.Items) == 0 || start >= res.TotalRecordCount {
			return all, nil
		}
	}
}
