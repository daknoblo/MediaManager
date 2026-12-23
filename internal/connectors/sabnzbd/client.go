// Package sabnzbd is a client for the API of SABnzbd. Requests carry the API key
// in their body, so that no address contains it, and errors neither repeat what
// was sent nor what the service wrote.
//
// Everything that changes something in SABnzbd is reserved for internal/fileops.
package sabnzbd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/httpx"
)

// Reasons a request failed.
var (
	// ErrNotConfigured reports a missing address or key.
	ErrNotConfigured = errors.New("SABnzbd is not set up")
	// ErrNotSent reports that no connection came about: SABnzbd cannot have
	// received anything.
	ErrNotSent = errors.New("SABnzbd cannot be reached")
	// ErrNoAnswer reports a connection that ended without an answer. Whatever was
	// asked for may have happened.
	ErrNoAnswer = errors.New("SABnzbd did not answer")
	// ErrDenied reports a wrong API key.
	ErrDenied = errors.New("SABnzbd refuses the API key")
	// ErrHost reports that SABnzbd does not accept requests under this name.
	ErrHost = errors.New("SABnzbd does not accept the host name of its address")
	// ErrAnswer reports something that is no answer of SABnzbd.
	ErrAnswer = errors.New("unexpected answer from SABnzbd")
	// ErrRejected reports that SABnzbd did not accept a job.
	ErrRejected = errors.New("SABnzbd did not accept the job")
)

const (
	maxAnswer     = 32 << 20
	timeout       = 20 * time.Second
	submitTimeout = 2 * time.Minute
)

// Client talks to one SABnzbd.
type Client struct {
	base string
	key  string
	http *http.Client
}

// New creates a client for the given address and API key.
func New(address, key string) *Client {
	return &Client{base: strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(address), "/"), "/api"), key: strings.TrimSpace(key), http: httpx.NewClient(0)}
}

func (c *Client) post(ctx context.Context, limit time.Duration, contentType string, body io.Reader) ([]byte, error) {
	if c.base == "" || c.key == "" {
		return nil, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api", body)
	if err != nil {
		return nil, ErrNotConfigured
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.http.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return nil, ErrNotSent
		}
		return nil, ErrNoAnswer
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		if bytes.Contains(raw, []byte("ostname verification")) {
			return nil, ErrHost
		}
		return nil, ErrDenied
	}
	if err != nil {
		return nil, ErrNoAnswer
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrAnswer, resp.StatusCode)
	}
	if len(raw) > maxAnswer {
		return nil, fmt.Errorf("%w: too long", ErrAnswer)
	}
	var problem struct {
		Status *bool  `json:"status"`
		Error  string `json:"error"`
	}
	if !json.Valid(raw) {
		return nil, ErrAnswer
	}
	if json.Unmarshal(raw, &problem) == nil && problem.Error != "" && problem.Status != nil && !*problem.Status {
		if strings.HasPrefix(problem.Error, "API Key") {
			return nil, ErrDenied
		}
		return nil, fmt.Errorf("%w: request refused", ErrAnswer)
	}
	return raw, nil
}

func (c *Client) call(ctx context.Context, q url.Values, out any) error {
	q.Set("output", "json")
	q.Set("apikey", c.key)
	raw, err := c.post(ctx, timeout, "application/x-www-form-urlencoded", strings.NewReader(q.Encode()))
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return ErrAnswer
	}
	return nil
}

// number accepts numbers written as text, which SABnzbd uses for most of them.
type number float64

func (n *number) UnmarshalJSON(raw []byte) error {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" || text == "true" || text == "false" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil {
		*n = 0
		return nil //nolint:nilerr // an odd number must not hide the whole queue
	}
	*n = number(v)
	return nil
}

func (n number) mb() int64 { return int64(float64(n) * (1 << 20)) }

// clock reads "1:02:03" and "1:01:02:03" with days in front.
func clock(text string) time.Duration {
	seconds := 0
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 4 {
		return 0
	}
	for i, factor := range []int{24, 60, 60, 1}[4-len(parts):] {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil || n < 0 || n > 1<<20 {
			return 0
		}
		seconds = (seconds + n) * factor
	}
	return time.Duration(seconds) * time.Second
}

// Job is one entry of the queue.
type Job struct {
	ID       string
	Name     string
	Category string
	Status   string
	Priority string
	Size     int64
	Left     int64
	Missing  int64
	TimeLeft time.Duration
	Added    time.Time
}

// Queue is what SABnzbd is working on.
type Queue struct {
	Version  string
	Paused   bool
	Speed    int64 // bytes per second
	Size     int64
	Left     int64
	TimeLeft time.Duration
	Free     int64 // bytes on the drive for finished downloads
	Jobs     []Job
}

func stamp(n number) time.Time {
	if n <= 0 || n > 1<<40 {
		return time.Time{}
	}
	return time.Unix(int64(n), 0)
}

// Queue returns the whole queue.
func (c *Client) Queue(ctx context.Context) (Queue, error) {
	var answer struct {
		Queue *struct {
			Version  string `json:"version"`
			Paused   bool   `json:"paused"`
			KBPerSec number `json:"kbpersec"`
			MB       number `json:"mb"`
			MBLeft   number `json:"mbleft"`
			TimeLeft string `json:"timeleft"`
			Disk     number `json:"diskspace2"`
			Slots    []struct {
				ID       string `json:"nzo_id"`
				Name     string `json:"filename"`
				Category string `json:"cat"`
				Status   string `json:"status"`
				Priority string `json:"priority"`
				MB       number `json:"mb"`
				MBLeft   number `json:"mbleft"`
				Missing  number `json:"mbmissing"`
				TimeLeft string `json:"timeleft"`
				Added    number `json:"time_added"`
			} `json:"slots"`
		} `json:"queue"`
	}
	if err := c.call(ctx, url.Values{"mode": {"queue"}}, &answer); err != nil {
		return Queue{}, err
	}
	q := answer.Queue
	if q == nil || q.Slots == nil {
		return Queue{}, ErrAnswer
	}
	out := Queue{Version: q.Version, Paused: q.Paused, Speed: int64(float64(q.KBPerSec) * 1024), Size: q.MB.mb(), Left: q.MBLeft.mb(), TimeLeft: clock(q.TimeLeft), Free: int64(float64(q.Disk) * (1 << 30))}
	for _, s := range q.Slots {
		out.Jobs = append(out.Jobs, Job{ID: s.ID, Name: s.Name, Category: s.Category, Status: strings.ToLower(s.Status), Priority: strings.ToLower(s.Priority),
			Size: s.MB.mb(), Left: s.MBLeft.mb(), Missing: s.Missing.mb(), TimeLeft: clock(s.TimeLeft), Added: stamp(s.Added)})
	}
	return out, nil
}

// Entry is one entry of the history. Jobs that are being repaired or unpacked are
// part of it as well.
type Entry struct {
	ID        string
	Name      string
	File      string // name of the handed over file
	Category  string
	Status    string
	Failure   string
	Storage   string
	Size      int64
	Completed time.Time
	Added     time.Time
}

// HistoryQuery selects entries. Without IDs and Search it returns the newest ones.
type HistoryQuery struct {
	IDs     []string
	Search  string
	Archive bool // entries somebody removed from the visible history
	Limit   int
}

// History returns entries of the history, newest first.
func (c *Client) History(ctx context.Context, q HistoryQuery) ([]Entry, error) {
	form := url.Values{"mode": {"history"}, "limit": {strconv.Itoa(max(1, q.Limit))}}
	if len(q.IDs) > 0 {
		form.Set("nzo_ids", strings.Join(q.IDs, ","))
	}
	if q.Search != "" {
		form.Set("search", q.Search)
	}
	if q.Archive {
		form.Set("archive", "1")
	}
	var answer struct {
		History *struct {
			Slots []struct {
				ID        string `json:"nzo_id"`
				Name      string `json:"name"`
				File      string `json:"nzb_name"`
				Category  string `json:"category"`
				Status    string `json:"status"`
				Failure   string `json:"fail_message"`
				Storage   string `json:"storage"`
				Bytes     number `json:"bytes"`
				Completed number `json:"completed"`
				Added     number `json:"time_added"`
			} `json:"slots"`
		} `json:"history"`
	}
	if err := c.call(ctx, form, &answer); err != nil {
		return nil, err
	}
	if answer.History == nil || answer.History.Slots == nil {
		return nil, ErrAnswer
	}
	out := make([]Entry, 0, len(answer.History.Slots))
	for _, s := range answer.History.Slots {
		out = append(out, Entry{ID: s.ID, Name: s.Name, File: s.File, Category: s.Category, Status: strings.ToLower(s.Status), Failure: s.Failure,
			Storage: s.Storage, Size: int64(s.Bytes), Completed: stamp(s.Completed), Added: stamp(s.Added)})
	}
	return out, nil
}

// FilesLeft counts the files of a job that still have to be loaded. Spare parts for
// repairs only count once SABnzbd needs them.
func (c *Client) FilesLeft(ctx context.Context, job string) (left, all int, err error) {
	var answer struct {
		Files []struct {
			Status string `json:"status"`
		} `json:"files"`
	}
	if err := c.call(ctx, url.Values{"mode": {"get_files"}, "value": {job}}, &answer); err != nil {
		return 0, 0, err
	}
	for _, f := range answer.Files {
		switch f.Status {
		case "finished":
			all++
		case "active":
			all++
			left++
		}
	}
	return left, all, nil
}

// Category is a category with the folder its downloads end up in.
type Category struct {
	Name string
	Dir  string // as entered in SABnzbd, relative to the folder for finished downloads
}

// DefaultCategory is what SABnzbd falls back to if it does not know a category.
const DefaultCategory = "*"

// Setup is what SABnzbd says about its categories and folders.
type Setup struct {
	Version    string
	Complete   string // folder for finished downloads
	Categories []Category
}

// Setup reads version, categories and folders.
func (c *Client) Setup(ctx context.Context) (Setup, error) {
	var out Setup
	var version struct {
		Version string `json:"version"`
	}
	if err := c.call(ctx, url.Values{"mode": {"version"}}, &version); err != nil {
		return out, err
	}
	if version.Version == "" {
		return out, ErrAnswer
	}
	out.Version = version.Version
	var categories struct {
		Config struct {
			Categories []struct {
				Name string `json:"name"`
				Dir  string `json:"dir"`
			} `json:"categories"`
		} `json:"config"`
	}
	if err := c.call(ctx, url.Values{"mode": {"get_config"}, "section": {"categories"}}, &categories); err != nil {
		return out, err
	}
	if len(categories.Config.Categories) == 0 {
		return out, ErrAnswer
	}
	for _, cat := range categories.Config.Categories {
		out.Categories = append(out.Categories, Category{Name: cat.Name, Dir: cat.Dir})
	}
	// Only this one value: the section contains passwords as well.
	var folder struct {
		Config struct {
			Misc struct {
				Complete string `json:"complete_dir"`
			} `json:"misc"`
		} `json:"config"`
	}
	if err := c.call(ctx, url.Values{"mode": {"get_config"}, "section": {"misc"}, "keyword": {"complete_dir"}}, &folder); err != nil {
		return out, err
	}
	out.Complete = folder.Config.Misc.Complete
	return out, nil
}

// Find returns a category by its exact name. SABnzbd itself also accepts names that
// only start alike, so nobody may rely on it.
func (s Setup) Find(name string) (Category, bool) {
	for _, c := range s.Categories {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}
	return Category{}, false
}

// Folder returns where finished downloads of a category end up, or an empty string
// if that cannot be told.
func (s Setup) Folder(name string) string {
	c, ok := s.Find(name)
	if !ok {
		if c, ok = s.Find(DefaultCategory); !ok {
			return ""
		}
	}
	dir := strings.TrimRight(strings.TrimSpace(c.Dir), "*")
	switch {
	case path.IsAbs(dir):
		return path.Clean(dir)
	case !path.IsAbs(s.Complete):
		return ""
	default:
		return path.Join(s.Complete, dir)
	}
}

// Priorities a job can have.
const (
	PriorityLow    = -1
	PriorityNormal = 0
	PriorityHigh   = 1
	PriorityForce  = 2
)

// NewJob is a job to be handed over.
type NewJob struct {
	Name     string // shown in SABnzbd, becomes the name of the folder
	File     string // name of the uploaded file
	Password string
	Category string
	Data     []byte
}

// Add hands over an NZB file and returns the ID of the job. ErrNotSent, ErrDenied,
// ErrHost and ErrRejected mean that there is no job. After any other error it is
// unknown whether there is one.
func (c *Client) Add(ctx context.Context, job NewJob) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	fields := [][2]string{{"mode", "addfile"}, {"output", "json"}, {"apikey", c.key}, {"cat", job.Category}, {"nzbname", job.Name}}
	if job.Password != "" {
		fields = append(fields, [2]string{"password", job.Password})
	}
	for _, f := range fields {
		if err := form.WriteField(f[0], f[1]); err != nil {
			return "", err
		}
	}
	part, err := form.CreateFormFile("name", job.File)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(job.Data); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	raw, err := c.post(ctx, submitTimeout, form.FormDataContentType(), &body)
	if err != nil {
		return "", err
	}
	var answer struct {
		Status *bool    `json:"status"`
		IDs    []string `json:"nzo_ids"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Status == nil {
		return "", ErrAnswer
	}
	switch {
	case len(answer.IDs) == 1 && ValidID(answer.IDs[0]):
		return answer.IDs[0], nil
	case !*answer.Status && len(answer.IDs) == 0:
		return "", ErrRejected
	default:
		return "", ErrAnswer
	}
}

// ValidID reports whether text looks like the ID of a job.
func ValidID(text string) bool {
	if text == "" || len(text) > 128 {
		return false
	}
	return strings.IndexFunc(text, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '_' && r != '-'
	}) < 0
}

// PauseAll and ResumeAll stop and start all downloads.
func (c *Client) PauseAll(ctx context.Context) error {
	return c.call(ctx, url.Values{"mode": {"pause"}}, nil)
}

func (c *Client) ResumeAll(ctx context.Context) error {
	return c.call(ctx, url.Values{"mode": {"resume"}}, nil)
}

func (c *Client) queue(ctx context.Context, name string, jobs []string, more ...string) error {
	q := url.Values{"mode": {"queue"}, "name": {name}, "value": {strings.Join(jobs, ",")}}
	for i := 0; i+1 < len(more); i += 2 {
		q.Set(more[i], more[i+1])
	}
	return c.call(ctx, q, nil)
}

// Pause stops jobs.
func (c *Client) Pause(ctx context.Context, jobs []string) error {
	return c.queue(ctx, "pause", jobs)
}

// Resume continues jobs.
func (c *Client) Resume(ctx context.Context, jobs []string) error {
	return c.queue(ctx, "resume", jobs)
}

// SetPriority changes the priority of jobs.
func (c *Client) SetPriority(ctx context.Context, jobs []string, priority int) error {
	return c.queue(ctx, "priority", jobs, "value2", strconv.Itoa(priority))
}

// Remove takes jobs off the queue. With files, what was loaded so far is deleted.
func (c *Client) Remove(ctx context.Context, jobs []string, files bool) error {
	if files {
		return c.queue(ctx, "delete", jobs, "del_files", "1")
	}
	return c.queue(ctx, "delete", jobs)
}

// Forget takes entries out of the visible history. With files, SABnzbd deletes the
// remains of failed downloads; finished ones always stay.
func (c *Client) Forget(ctx context.Context, jobs []string, files bool) error {
	q := url.Values{"mode": {"history"}, "name": {"delete"}, "value": {strings.Join(jobs, ",")}}
	if files {
		q.Set("del_files", "1")
	}
	return c.call(ctx, q, nil)
}
