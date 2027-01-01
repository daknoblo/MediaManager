package acquisition

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/releases"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Download is a confirmed release with its state.
type Download = store.Download

// Search is a search for releases.
type Search = store.Search

// SearchStep is what one indexer was asked and answered.
type SearchStep = store.SearchStep

// JobView is a job of the queue.
type JobView struct {
	sabnzbd.Job
	Download  *Download // nil for jobs of others
	FilesLeft int
	Files     int // 0 if not known
}

// Percent is how much of the job is loaded.
func (j JobView) Percent() int { return percent(j.Job) }

// EntryView is an entry of the history of SABnzbd.
type EntryView struct {
	sabnzbd.Entry
	Download *Download
}

// Overview is everything about downloads somebody may see.
type Overview struct {
	Health    Health
	Version   string
	Paused    bool
	Speed     int64
	Size      int64
	Left      int64
	TimeLeft  time.Duration
	Free      int64
	Jobs      []JobView
	History   []EntryView
	Downloads []Download // those that are not in SABnzbd or not there yet, and ended ones
	WhatIf    bool       // loading would only be shown
}

const downloadsShown = 100

// jobDownloads returns the downloads behind jobs.
func (s *Service) jobDownloads(ctx context.Context, jobs []sabnzbd.Job, entries []sabnzbd.Entry) (map[string]*Download, error) {
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	list, err := s.store.DownloadsByJob(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]*Download{}
	for i := range list {
		out[list[i].Job] = &list[i]
	}
	return out, nil
}

// job reports whether the actor may know about a job. Jobs of others are judged by
// where they will end up.
func (v sight) job(id, category string, setup sabnzbd.Setup, mine map[string]*Download) bool {
	if d := mine[id]; d != nil && !v.download(*d) {
		return false
	}
	return v.category(setup, category)
}

func (v sight) entry(e sabnzbd.Entry, setup sabnzbd.Setup, mine map[string]*Download) bool {
	return v.job(e.ID, e.Category, setup, mine) && v.place(e.Storage)
}

// Overview returns the state of all downloads. watching keeps it current.
func (s *Service) Overview(ctx context.Context, actor domain.Actor, watching bool) (Overview, error) {
	if !actor.Can(domain.LibraryView) {
		return Overview{}, domain.ErrForbidden
	}
	if watching {
		s.live.watch(s.now())
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return Overview{}, err
	}
	l := &s.live
	l.mu.Lock()
	health, queue, history, setup, files := l.health, l.queue, l.history, l.setup, l.files
	l.mu.Unlock()
	health.Configured, _ = s.Configured()
	out := Overview{Health: health, Version: queue.Version, Paused: queue.Paused, Free: queue.Free, WhatIf: s.onlyShown()}
	mine, err := s.jobDownloads(ctx, queue.Jobs, history)
	if err != nil {
		return out, err
	}
	out.Jobs, out.Speed, out.TimeLeft = see.queue(queue, setup, mine, files)
	shown := map[int64]bool{}
	for _, j := range out.Jobs {
		if j.Download != nil {
			shown[j.Download.ID] = true
		}
		out.Size, out.Left = out.Size+j.Size, out.Left+j.Left
	}
	for _, e := range history {
		if see.entry(e, setup, mine) {
			out.History = append(out.History, EntryView{Entry: e, Download: mine[e.ID]})
		}
	}
	all, err := s.store.Downloads(ctx, 2*downloadsShown)
	if err != nil {
		return out, err
	}
	for _, d := range see.visible(all) {
		if !shown[d.ID] && len(out.Downloads) < downloadsShown {
			out.Downloads = append(out.Downloads, d)
		}
	}
	return out, nil
}

// queue returns the jobs somebody may know about, with speed and remaining time.
func (v sight) queue(q sabnzbd.Queue, setup sabnzbd.Setup, mine map[string]*Download, files map[string]left) ([]JobView, int64, time.Duration) {
	var out []JobView
	for _, j := range q.Jobs {
		if v.job(j.ID, j.Category, setup, mine) {
			out = append(out, JobView{Job: j, Download: mine[j.ID], FilesLeft: files[j.ID].files, Files: files[j.ID].all})
		}
	}
	if len(out) == len(q.Jobs) {
		return out, q.Speed, q.TimeLeft
	}
	speed, left := alone(out, q.Speed)
	return out, speed, left
}

// alone returns speed and remaining time as if there were no other jobs, and changes the
// jobs accordingly: SABnzbd counts everything that comes before them.
func alone(jobs []JobView, speed int64) (int64, time.Duration) {
	if !slices.ContainsFunc(jobs, func(j JobView) bool { return j.Status == "downloading" }) {
		speed = 0
	}
	var left int64
	var total time.Duration
	for i := range jobs {
		jobs[i].TimeLeft = 0
		if jobs[i].Status == "paused" || speed <= 0 {
			continue
		}
		left += jobs[i].Left
		total = time.Duration(float64(left)/float64(speed)) * time.Second
		jobs[i].TimeLeft = total
	}
	return speed, total
}

// Download returns one download with its job, if SABnzbd has it.
func (s *Service) Download(ctx context.Context, actor domain.Actor, id int64) (Download, *JobView, error) {
	d, err := s.downloadFor(ctx, actor, id)
	if err != nil || d.Job == "" {
		return d, nil, err
	}
	jobs, _, err := s.visible(ctx, actor)
	if err != nil {
		return d, nil, err
	}
	for i := range jobs {
		if jobs[i].ID == d.Job {
			return d, &jobs[i], nil
		}
	}
	return d, nil, nil
}

// visible returns the jobs of the queue somebody may know about, and the speed.
func (s *Service) visible(ctx context.Context, actor domain.Actor) ([]JobView, int64, error) {
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	s.live.mu.Lock()
	queue, setup, files := s.live.queue, s.live.setup, s.live.files
	s.live.mu.Unlock()
	mine, err := s.jobDownloads(ctx, queue.Jobs, nil)
	if err != nil {
		return nil, 0, err
	}
	jobs, speed, _ := see.queue(queue, setup, mine, files)
	return jobs, speed, nil
}

// DownloadList returns downloads somebody may see, active ones first.
func (s *Service) DownloadList(ctx context.Context, actor domain.Actor, limit int) ([]Download, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, err
	}
	list, err := s.store.Downloads(ctx, limit)
	return see.visible(list), err
}

// OfTitle returns the downloads of a title somebody may see.
func (s *Service) OfTitle(ctx context.Context, actor domain.Actor, kind string, id int64) ([]Download, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, err
	}
	list, err := s.store.DownloadsOf(ctx, kind, id)
	return see.visible(list), err
}

// Totals are numbers for the menu and the start page.
type Totals struct {
	Configured bool
	Problem    string
	Active     int
	Attention  int // unclear, failed lately or waiting for somebody
	Speed      int64
	Left       int64
}

// Totals counts what somebody may see.
func (s *Service) Totals(ctx context.Context, actor domain.Actor) (Totals, error) {
	list, err := s.DownloadList(ctx, actor, downloadsShown)
	if err != nil {
		return Totals{}, err
	}
	_, speed, err := s.visible(ctx, actor)
	if err != nil {
		return Totals{}, err
	}
	s.live.mu.Lock()
	out := Totals{Problem: s.live.health.Problem, Speed: speed}
	s.live.mu.Unlock()
	out.Configured, _ = s.Configured()
	for _, d := range list {
		switch {
		case d.State == domain.DownloadUnclear && d.Problem != "", d.State == domain.DownloadWaiting && d.Problem != "":
			out.Attention++
			out.Active++
		case d.State.Active():
			out.Active++
			out.Left += d.Size * int64(100-d.Percent) / 100
		case d.State == domain.DownloadFailed && s.now().Sub(d.FinishedAt) < 24*time.Hour:
			out.Attention++
		}
	}
	return out, nil
}

// Offer is a release with a judgement.
type Offer struct {
	store.Hit
	releases.Verdict
	Clean    string    // name without a password
	Download *Download // the newest one of this release
	Grabs    bool      // the indexer allows a download as far as is known
	// Compared says how it compares with what is there, whatever was looked for. The
	// verdict is empty if there is nothing.
	Compared quality.Comparison
}

// Result is a search with what it found, the most useful first.
type Result struct {
	store.Search
	Offers  []Offer
	Fitting int
	Have    []*domain.File // what is there of it
	Profile quality.Profile
	// Active is another download for the same part of the title.
	Active  *Download
	Usable  bool   // young enough to choose from
	WhatIf  bool   // loading would only be shown
	Waiting Health // of Prowlarr
	Terms   Terms  // what it is looked for by
}

// onlyShown reports whether loading would have no effect at the moment.
func (s *Service) onlyShown() bool {
	reason, err := s.ops.Decide(domain.SystemActor(), fileops.Submit)
	return err != nil || reason != ""
}

// parts returns how many files a release for a scope consists of, or 0.
func (s *Service) parts(ctx context.Context, q store.Search) (int, error) {
	if q.Title.Kind == media.MediaMovie || q.Scope.Episode > 0 {
		return 1, nil
	}
	t, err := s.store.Title(ctx, q.Title.Kind, q.Title.TMDBID, store.UseNone)
	if err != nil || t == nil {
		return 0, err
	}
	n := 0
	for _, sn := range t.Seasons {
		if sn.Number == q.Scope.Season || (q.Scope.All() && sn.Number > 0) {
			n += sn.EpisodeCount
		}
	}
	return n, nil
}

// together reads a search and what it has found. The search can end between the two: what was
// found would be there then, but still as if it was going on and without the names it is judged by.
func together(search func() (store.Search, error), found func() ([]store.Hit, error)) (store.Search, []store.Hit, error) {
	q, err := search()
	if err != nil {
		return q, nil, err
	}
	hits, err := found()
	if err != nil || !q.State.Open() {
		return q, hits, err
	}
	if q, err = search(); err != nil || q.State.Open() {
		return q, hits, err
	}
	hits, err = found()
	return q, hits, err
}

// Result judges what a search has found, by what the asking person may know.
func (s *Service) Result(ctx context.Context, actor domain.Actor, id int64) (Result, error) {
	q, hits, err := together(func() (store.Search, error) { return s.searchFor(ctx, actor, id) }, func() ([]store.Hit, error) { return s.store.Hits(ctx, id) })
	if err != nil {
		return Result{}, err
	}
	out := Result{Search: q, WhatIf: s.onlyShown(), Usable: s.usable(q)}
	s.budget.mu.Lock()
	out.Waiting = s.budget.health
	s.budget.mu.Unlock()
	if out.Profile, err = s.files.Profile(ctx, actor); err != nil {
		return out, err
	}
	view := actor
	if q.Origin == domain.OriginWish {
		view = domain.AnyoneActor()
	}
	if out.Have, err = s.present(ctx, view, q.Title.Kind, q.Title.TMDBID, q.Scope, q.FileID); err != nil {
		return out, err
	}
	// Whoever looks for what is missing does not want to hear that a release is no better
	// than the rest of the season, but that something is there is worth knowing.
	judged := out.Have
	if q.Purpose == domain.PurposeMissing {
		judged = nil
	}
	parts := 0
	if len(out.Have) > 0 {
		if parts, err = s.parts(ctx, q); err != nil {
			return out, err
		}
	}
	if out.Terms, err = s.terms(ctx, actor, q); err != nil {
		return out, err
	}
	identities := make([]string, len(hits))
	for i, h := range hits {
		identities[i] = h.Identity
	}
	downloads, err := s.store.DownloadsByIdentity(ctx, identities)
	if err != nil {
		return out, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return out, err
	}
	of := map[string]*Download{}
	downloads = see.visible(downloads)
	for i := range downloads {
		if d := &downloads[i]; of[d.Identity] == nil || (d.State.Active() && !of[d.Identity].State.Active()) {
			of[d.Identity] = d
		}
	}
	goal := s.goal(ctx, q, out.Profile, judged)
	for _, h := range hits {
		o := Offer{Hit: h, Verdict: judge(goal, h.Name, h.Size, h.ByID, h.ByTerm), Download: of[h.Identity], Grabs: true}
		o.Clean, _ = releases.Password(h.Name)
		if ix, ok := s.knownIndexer(h.IndexerID); ok {
			o.Grabs = ix.Grabs()
		}
		if tech := o.Release.Tech; h.Size > 0 {
			o.Compared = out.Profile.Foresee(quality.Promise{Size: h.Size, Parts: parts, Tech: tech, Several: o.Release.Multi}, out.Have)
		}
		if o.Fits {
			out.Fitting++
		}
		out.Offers = append(out.Offers, o)
	}
	slices.SortStableFunc(out.Offers, func(a, b Offer) int {
		if a.Fits && b.Fits && a.Grabs != b.Grabs {
			if a.Grabs {
				return -1
			}
			return 1 // it could not be loaded now
		}
		return goal.Rank(a.Verdict, b.Verdict, a.Size, b.Size)
	})
	all, err := s.store.DownloadsOf(ctx, q.Title.Kind, q.Title.TMDBID)
	if err != nil {
		return out, err
	}
	all = see.visible(all)
	for i := range all {
		if d := &all[i]; d.State.Active() && overlaps(d.Scope, q.Scope) {
			out.Active = d
			break
		}
	}
	return out, nil
}

func overlaps(a, b domain.Scope) bool {
	return a.All() || b.All() || (a.Season == b.Season && (a.Episode == 0 || b.Episode == 0 || a.Episode == b.Episode))
}

func (s *Service) goal(ctx context.Context, q store.Search, p quality.Profile, have []*domain.File) releases.Goal {
	g := releases.Goal{Purpose: q.Purpose, Series: q.Title.Kind == media.MediaSeries, Scope: q.Scope, Names: q.Names, Year: q.Title.Year, Original: q.Title.OriginalLanguage, Profile: p, Have: have}
	if len(g.Names) == 0 {
		g.Names = []string{q.Title.Name}
	}
	if len(have) == 0 && g.Purpose != domain.PurposeMissing {
		g.Purpose = domain.PurposeMissing // it is gone in the meantime
	}
	if !g.Series || q.Scope.Episode > 0 {
		g.Minutes = q.Title.Runtime
	}
	return g
}

// SearchList returns the newest searches somebody may see.
func (s *Service) SearchList(ctx context.Context, actor domain.Actor, limit int) ([]store.Search, error) {
	if !actor.Can(domain.Download) {
		return nil, domain.ErrForbidden
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, err
	}
	list, err := s.store.SearchesAsked(ctx, limit)
	return slices.DeleteFunc(list, func(q store.Search) bool { return !see.search(q) }), err
}

// FoundForGaps returns what the regular search has found and nobody has decided about, with
// the release that fits best.
func (s *Service) FoundForGaps(ctx context.Context, actor domain.Actor) ([]Trace, error) {
	if !actor.Can(domain.Download) || !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return nil, err
	}
	list, err := s.store.FoundForGaps(ctx)
	if err != nil {
		return nil, err
	}
	downloads, err := s.store.ActiveDownloads(ctx)
	if err != nil {
		return nil, err
	}
	downloads = see.visible(downloads)
	var out []Trace
	for _, q := range list {
		t := Trace{Search: q, Usable: s.usable(q)}
		if !t.Usable || !see.search(q) || slices.ContainsFunc(downloads, func(d store.Download) bool { return d.Title.Key() == q.Title.Key() && overlaps(d.Scope, q.Scope) }) {
			continue
		}
		if t.Fits, t.Best, err = s.fits(ctx, actor, q); err != nil {
			return nil, err
		}
		if t.Fits > 0 {
			out = append(out, t)
		}
	}
	return out, nil
}

// Findings about the category of SABnzbd.
const (
	PlaceMissing = "missing" // SABnzbd does not have the category
	PlaceShared  = "shared"  // its folder is the one of all other downloads, or inside of it
	PlaceLibrary = "library" // its folder is part of the library
	PlaceOutside = "outside" // not below the root of the media folders
	PlaceUnknown = "unknown"
)

// Place says where downloads of MediaManager end up.
type Place struct {
	Category string
	Folder   string
	Finding  string // empty if everything is fine
}

// Connections is what the settings show about both services.
type Connections struct {
	SABnzbd  Health
	Version  string
	Place    Place
	Prowlarr Health
	Indexers []IndexerState
	Reserve  int
	Warnings int
	Release  string // version of Prowlarr
}

// Connections returns the state of both services for people who set them up.
func (s *Service) Connections(ctx context.Context, actor domain.Actor, fresh bool) (Connections, error) {
	if !actor.Can(domain.Settings) {
		return Connections{}, domain.ErrForbidden
	}
	if fresh {
		quick, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		_ = s.poll(quick, true)
		_, _ = s.budgets(quick, 0)
	}
	settings := s.cfg.Get().Downloads
	l := &s.live
	l.mu.Lock()
	out := Connections{SABnzbd: l.health, Version: l.setup.Version, Reserve: settings.ReservePercent}
	setup := l.setup
	l.mu.Unlock()
	out.Indexers, out.Prowlarr, out.Warnings, out.Release = s.indexerView(true)
	out.SABnzbd.Configured, out.Prowlarr.Configured = settings.SABnzbd.Ready(), settings.Prowlarr.Ready()
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return out, err
	}
	out.Place = place(setup, settings.Category, s.files.Root(), folders)
	return out, nil
}

func (s *Service) indexerView(watching bool) ([]IndexerState, Health, int, string) {
	b := &s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := s.now(); watching {
		if now.Sub(b.watched) >= indexersShown && (b.health.Problem == "" || !now.Before(b.health.Next)) {
			select {
			case b.wake <- struct{}{}: // what is shown can be minutes old
			default:
			}
		}
		b.watched = now
	}
	return slices.Clone(b.list), b.health, b.warnings, b.version
}

// Indexers returns the indexers with their limits for people who search.
func (s *Service) Indexers(_ context.Context, actor domain.Actor) ([]IndexerState, Health, error) {
	if !actor.Can(domain.Download) {
		return nil, Health{}, domain.ErrForbidden
	}
	list, health, _, _ := s.indexerView(true)
	_, health.Configured = s.Configured()
	return list, health, nil
}

// Services returns whether both services answer.
func (s *Service) Services() (sab, indexers Health) {
	s.live.mu.Lock()
	sab = s.live.health
	s.live.mu.Unlock()
	s.budget.mu.Lock()
	indexers = s.budget.health
	s.budget.mu.Unlock()
	sab.Configured, indexers.Configured = s.Configured()
	return sab, indexers
}

func place(setup sabnzbd.Setup, category, root string, folders []domain.Folder) Place {
	out := Place{Category: category}
	if len(setup.Categories) == 0 {
		out.Finding = PlaceUnknown
		return out
	}
	if _, ok := setup.Find(category); !ok {
		out.Finding = PlaceMissing
		return out
	}
	out.Folder = setup.Folder(category)
	common := setup.Folder(sabnzbd.DefaultCategory)
	if out.Folder == "" {
		out.Finding = PlaceUnknown
		return out
	}
	if common != "" && (out.Folder == common || strings.HasPrefix(out.Folder, strings.TrimSuffix(path.Clean(common), "/")+"/")) {
		out.Finding = PlaceShared
		return out
	}
	at, ok := target(root, out.Folder)
	if !ok {
		out.Finding = PlaceOutside
		return out
	}
	for _, f := range folders {
		if f.Role.Library() && (strings.EqualFold(at, f.Path) || strings.HasPrefix(strings.ToLower(at), strings.ToLower(f.Path)+"/")) {
			out.Finding = PlaceLibrary
		}
	}
	return out
}
