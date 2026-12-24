// Package fakes answers like SABnzbd and Prowlarr, for tests and for trying out the
// interface without either.
package fakes

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Credentials the servers accept, and the file they hand out.
const (
	SABKey      = "sab-secret-key"
	ProwlarrKey = "prowlarr-secret-key"
	IndexerKey  = "indexer-secret-key"
	NZB         = `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file subject="x"><segments><segment>a@b</segment></segments></file></nzb>`
)

// Job is a job of SABnzbd.
type Job struct {
	ID, Name, Category, Status, Priority, File string
	MB, Left                                   float64
	Storage, Failure                           string
	Archived                                   bool
}

// SAB answers like SABnzbd. Its faults decide how a hand-over ends.
type SAB struct {
	*httptest.Server
	mu         sync.Mutex
	Queue      []*Job
	History    []*Job
	Categories map[string]string
	Paused     bool
	Adds       int    // hand-overs that arrived
	Fault      string // of the next hand-over: "lost answer", "lost request", "refused"
	Deaf       bool   // confirms changes without carrying them out
	Deleted    []string
	Down       bool
	Root       string // where it sees the media folders, /data by default
	Spaces     bool   // replaces dots in names, as one of its settings does
}

// NewSAB starts a server with the category of MediaManager.
func NewSAB() *SAB {
	f := &SAB{Root: "/data", Categories: map[string]string{"*": "", "mediamanager": "../loading"}}
	f.Server = httptest.NewServer(f)
	return f
}

// Set changes the server while it runs.
func (f *SAB) Set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// Jobs counts the jobs.
func (f *SAB) Jobs() (queue, history int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Queue), len(f.History)
}

func hangUp(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func (f *SAB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		hangUp(w)
		return
	}
	if r.URL.RawQuery != "" || r.URL.Path != "/api" {
		http.Error(w, "the key must not be part of the address", http.StatusTeapot)
		return
	}
	_ = r.ParseMultipartForm(1 << 20)
	if r.FormValue("apikey") != SABKey {
		http.Error(w, "API Key Incorrect", http.StatusForbidden)
		return
	}
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	done := func() { answer(map[string]any{"status": true}) }
	ids := strings.Split(r.FormValue("value"), ",")
	pick := func(apply func(*Job)) {
		for _, j := range f.Queue {
			if slices.Contains(ids, j.ID) && !f.Deaf {
				apply(j)
			}
		}
		done()
	}
	switch mode := r.FormValue("mode") + "/" + r.FormValue("name"); mode {
	case "version/":
		answer(map[string]any{"version": "5.0.0"})
	case "get_config/":
		if r.FormValue("section") == "categories" {
			var list []map[string]any
			for name, dir := range f.Categories {
				list = append(list, map[string]any{"name": name, "dir": dir})
			}
			answer(map[string]any{"config": map[string]any{"categories": list}})
			return
		}
		answer(map[string]any{"config": map[string]any{"misc": map[string]any{"complete_dir": f.Root + "/complete"}}})
	case "addfile/":
		f.Adds++
		fault := f.Fault
		f.Fault = ""
		switch fault {
		case "lost request":
			hangUp(w)
			return
		case "refused":
			answer(map[string]any{"status": false, "nzo_ids": []string{}})
			return
		}
		_, header, err := r.FormFile("name")
		if err != nil {
			answer(map[string]any{"status": false, "error": "expects one parameter"})
			return
		}
		name, cat := r.FormValue("nzbname"), r.FormValue("cat")
		if _, ok := f.Categories[cat]; !ok {
			cat = "*"
		}
		if f.Spaces {
			name = strings.ReplaceAll(name, ".", " ")
		}
		j := &Job{ID: fmt.Sprintf("SABnzbd_nzo_%d", f.Adds), Name: name, Category: cat, Status: "Downloading", Priority: "Normal", File: header.Filename, MB: 1000, Left: 1000}
		f.Queue = append(f.Queue, j)
		if fault == "lost answer" {
			hangUp(w)
			return
		}
		answer(map[string]any{"status": true, "nzo_ids": []string{j.ID}})
	case "queue/":
		slots := []map[string]any{}
		for _, j := range f.Queue {
			slots = append(slots, map[string]any{"nzo_id": j.ID, "filename": j.Name, "cat": j.Category, "status": j.Status, "priority": j.Priority, "mb": fmt.Sprint(j.MB), "mbleft": fmt.Sprint(j.Left), "timeleft": "0:10:00"})
		}
		answer(map[string]any{"queue": map[string]any{"version": "5.0.0", "paused": f.Paused, "kbpersec": "12288.0", "diskspace2": "812.5", "timeleft": "0:10:00", "slots": slots}})
	case "queue/pause":
		pick(func(j *Job) { j.Status = "Paused" })
	case "queue/resume":
		pick(func(j *Job) { j.Status = "Downloading" })
	case "queue/priority":
		pick(func(j *Job) {
			j.Priority = map[string]string{"-1": "Low", "0": "Normal", "1": "High", "2": "Force"}[r.FormValue("value2")]
		})
	case "queue/delete":
		if !f.Deaf {
			f.Queue = slices.DeleteFunc(f.Queue, func(j *Job) bool { return slices.Contains(ids, j.ID) })
			if r.FormValue("del_files") == "1" {
				f.Deleted = append(f.Deleted, ids...)
			}
		}
		done()
	case "history/delete":
		for _, j := range f.History {
			if slices.Contains(ids, j.ID) {
				j.Archived = true
			}
		}
		done()
	case "pause/", "resume/":
		if !f.Deaf {
			f.Paused = mode == "pause/"
		}
		done()
	case "history/":
		slots := []map[string]any{}
		for _, j := range f.History {
			wanted := r.FormValue("nzo_ids")
			if (wanted != "" && !slices.Contains(strings.Split(wanted, ","), j.ID)) || j.Archived != (r.FormValue("archive") == "1") ||
				!strings.Contains(strings.ToLower(j.Name), strings.ToLower(r.FormValue("search"))) {
				continue
			}
			slots = append(slots, map[string]any{"nzo_id": j.ID, "name": j.Name, "nzb_name": j.File, "category": j.Category, "status": j.Status, "storage": j.Storage, "fail_message": j.Failure, "bytes": int64(max(j.MB, 0.001) * (1 << 20)), "completed": time.Now().Add(-time.Minute).Unix()})
		}
		answer(map[string]any{"history": map[string]any{"slots": slots}})
	case "get_files/":
		answer(map[string]any{"files": []map[string]any{{"status": "finished"}, {"status": "active"}, {"status": "queued"}}})
	default:
		answer(map[string]any{"status": false, "error": "not implemented"})
	}
}

// Finish moves the first job to the history.
func (f *SAB) Finish(status, storage, failure string) {
	f.Set(func() {
		j := f.Queue[0]
		f.Queue = f.Queue[1:]
		j.Status, j.Storage, j.Failure = status, storage, failure
		f.History = append([]*Job{j}, f.History...)
	})
}

// Step loads some megabytes of the first job that is not paused, and ends it when
// everything is there.
func (f *SAB) Step(mb float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Paused {
		return
	}
	for i, j := range f.Queue {
		if j.Status == "Paused" {
			continue
		}
		j.Status, j.Left = "Downloading", max(0, j.Left-mb)
		if j.Left == 0 {
			f.Queue = slices.Delete(f.Queue, i, i+1)
			j.Status, j.Storage = "Completed", f.Root+"/loading/"+j.Name
			f.History = append([]*Job{j}, f.History...)
		}
		return
	}
}

// Indexer is an indexer of Prowlarr.
type Indexer struct {
	ID                     int64
	Name                   string
	QueryLimit, GrabLimit  int
	Queries, Grabs         int
	Movie, TV              []string
	DisabledTill           time.Time
	Releases               []string // names, found by ID
	Named                  []string // names, found by text
	Redirect               string   // where its files lead to, empty for the file itself
	Size                   int64
	Disabled, HourlyLimits bool
	Late                   int // searches that were counted, but do not show in the numbers yet
}

// Offer is a release an indexer has.
type Offer struct {
	Name string
	Size int64
}

// Prowlarr answers like Prowlarr and counts like it.
type Prowlarr struct {
	// Answer invents releases instead of using the lists of the indexers.
	Answer func(url.Values) []Offer
	// Before is called for every indexer that is asked, before it counts that.
	Before func(ix *Indexer)
	// Lost carries searches out and counts them, but the answer never arrives.
	Lost bool

	*httptest.Server
	mu       sync.Mutex
	Indexers []*Indexer
	Searches []url.Values
	Down     bool
	Broken   bool // answers searches with an empty list and blocks the indexers
	Files    *httptest.Server
	Loads    int
}

// NewProwlarr starts a server with these indexers.
func NewProwlarr(indexers ...*Indexer) *Prowlarr {
	f := &Prowlarr{Indexers: indexers}
	f.Server = httptest.NewServer(f)
	f.Files = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Referer") != "" || r.URL.Query().Get("apikey") != IndexerKey {
			http.Error(w, "credentials of another server", http.StatusTeapot)
			return
		}
		f.mu.Lock()
		f.Loads++
		f.mu.Unlock()
		_, _ = io.WriteString(w, NZB)
	}))
	return f
}

// Set changes the server while it runs.
func (f *Prowlarr) Set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// Asked returns the searches so far.
func (f *Prowlarr) Asked() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Searches)
}

func (f *Prowlarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		hangUp(w)
		return
	}
	if r.Header.Get("X-Api-Key") != ProwlarrKey || r.URL.Query().Has("apikey") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	q := r.URL.Query()
	switch r.URL.Path {
	case "/api/v1/system/status":
		answer(map[string]any{"appName": "Prowlarr", "version": "2.0.0"})
	case "/api/v1/health":
		answer([]any{})
	case "/api/v1/indexer":
		list := []any{map[string]any{"id": 99, "name": "Torrents", "protocol": "torrent", "enable": true, "supportsSearch": true}}
		for _, ix := range f.Indexers {
			unit := 0
			if ix.HourlyLimits {
				unit = 1
			}
			fields := []any{map[string]any{"name": "baseUrl", "value": f.Files.URL}, map[string]any{"name": "apiKey", "value": "********"}, map[string]any{"name": "baseSettings.limitsUnit", "value": unit}}
			if ix.QueryLimit > 0 {
				fields = append(fields, map[string]any{"name": "baseSettings.queryLimit", "value": ix.QueryLimit})
			}
			if ix.GrabLimit > 0 {
				fields = append(fields, map[string]any{"name": "baseSettings.grabLimit", "value": ix.GrabLimit})
			}
			list = append(list, map[string]any{"id": ix.ID, "name": ix.Name, "protocol": "usenet", "enable": !ix.Disabled, "supportsSearch": true,
				"capabilities": map[string]any{"movieSearchParams": ix.Movie, "tvSearchParams": ix.TV}, "fields": fields})
		}
		answer(list)
	case "/api/v1/indexerstats":
		list := []any{}
		for _, ix := range f.Indexers {
			list = append(list, map[string]any{"indexerId": ix.ID, "numberOfQueries": ix.Queries - ix.Late, "numberOfRssQueries": 0, "numberOfGrabs": ix.Grabs})
		}
		answer(map[string]any{"indexers": list})
	case "/api/v1/indexerstatus":
		list := []any{}
		for _, ix := range f.Indexers {
			if !ix.DisabledTill.IsZero() {
				list = append(list, map[string]any{"indexerId": ix.ID, "disabledTill": ix.DisabledTill})
			}
		}
		answer(list)
	case "/api/v1/search":
		f.Searches = append(f.Searches, q)
		list := []any{}
		for _, ix := range f.Indexers {
			if !slices.Contains(q["indexerIds"], strconv.FormatInt(ix.ID, 10)) {
				continue
			}
			if f.Before != nil {
				f.Before(ix)
			}
			if ix.QueryLimit > 0 && ix.Queries >= ix.QueryLimit {
				continue // Prowlarr itself does not ask any more, and says nothing about it
			}
			ix.Queries++
			if f.Broken {
				ix.DisabledTill = time.Now().Add(time.Hour)
				continue
			}
			names := ix.Named
			if q.Get("type") != "search" {
				names = ix.Releases
			}
			size := ix.Size
			if size == 0 {
				size = 5e9
			}
			offers := []Offer{}
			for _, name := range names {
				offers = append(offers, Offer{name, size})
			}
			if f.Answer != nil {
				offers = f.Answer(q)
			}
			for i, o := range offers {
				name, size := o.Name, o.Size
				link := url.Values{"apikey": {ProwlarrKey}, "link": {fmt.Sprintf("protected-%d-%d", ix.ID, i)}, "file": {name}}
				list = append(list, map[string]any{"guid": fmt.Sprintf("guid-%d-%s", ix.ID, name), "title": name, "indexerId": ix.ID, "indexer": ix.Name, "protocol": "usenet", "size": size,
					"publishDate": "2025-01-02T03:04:05Z", "downloadUrl": fmt.Sprintf("%s/%d/download?%s", f.URL, ix.ID, link.Encode())})
			}
		}
		if f.Lost {
			hangUp(w)
			return
		}
		answer(list)
	default:
		for _, ix := range f.Indexers {
			if r.URL.Path == fmt.Sprintf("/%d/download", ix.ID) && strings.HasPrefix(q.Get("link"), "protected-") {
				if ix.GrabLimit > 0 && ix.Grabs >= ix.GrabLimit {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				ix.Grabs++
				to := ix.Redirect
				if to == "" {
					to = f.Files.URL + "/file.nzb"
				}
				http.Redirect(w, r, to+"?apikey="+IndexerKey, http.StatusMovedPermanently)
				return
			}
		}
		http.NotFound(w, r)
	}
}

// Close ends the server and the one its indexers keep their files on.
func (f *Prowlarr) Close() {
	f.Server.Close()
	f.Files.Close()
}
