package demodata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Region is the country the invented services are in.
const Region = seedRegion

// arrivals are what lies in the download folder while the demo runs.
func arrivals() []seedFile {
	german := domain.Track{Codec: "ac3", Language: "de", Channels: 6, Layout: "5.1", Bitrate: 448_000}
	english := domain.Track{Codec: "eac3", Language: "en", Channels: 6, Layout: "5.1", Bitrate: 640_000}
	hevc := func(minutes float64, width, height int) domain.Technical {
		return video(minutes, width, height, "hevc", domain.RangeSDR, 10, []domain.Track{german, english}, "de", "en")
	}
	return []seedFile{
		{path: "Pale.Horizon.2009.German.DL.1080p.WEB.x265-FAKE/pale.horizon.mkv", size: 4.1, tech: hevc(103, 1920, 1080)},
		{path: "Neon.Harbour.S01E02.German.DL.1080p.WEB.x265-FAKE/neon.harbour.s01e02.mkv", size: 1.3, tech: hevc(43, 1920, 1080)},
		{path: "Neon.Harbour.S01E03.German.DL.1080p.WEB.x265-FAKE/neon.harbour.s01e03.mkv", size: 1.2, tech: hevc(43, 1920, 1080)},
		{path: "Glasshouse.2004.German.DL.1080p.BluRay.x265-FAKE/glasshouse.mkv", size: 5.2, tech: hevc(98, 1920, 1080)},
		{path: "Harbour.Voices.DOKU.German.1080p.WEB.x265-FAKE/Harbour.Voices.Teil.1.mkv", size: 1.1, tech: hevc(44, 1920, 1080)},
		{path: "Harbour.Voices.DOKU.German.1080p.WEB.x265-FAKE/Harbour.Voices.Teil.2.mkv", size: 1.2, tech: hevc(45, 1920, 1080)},
		{path: "Harbour.Voices.DOKU.German.1080p.WEB.x265-FAKE/Harbour.Voices.Teil.3.mkv", size: 1.1, tech: hevc(43, 1920, 1080)},
		{path: "family-evening-part-2.mkv", size: 2.2, tech: hevc(64, 1920, 1080)},
	}
}

// Prober knows what the invented files in the download folder would contain.
type Prober struct{}

// Available implements inventory.Prober.
func (Prober) Available() bool { return true }

// Probe implements inventory.Prober.
func (Prober) Probe(_ context.Context, f *os.File) (domain.Technical, error) {
	list := arrivals()
	for _, folder := range seedFolders() {
		if folder.Role == domain.RoleDownload {
			list = append(list, folder.files...)
		}
	}
	for _, a := range list {
		if path.Base(a.path) == filepath.Base(f.Name()) {
			return a.tech, nil
		}
	}
	return domain.Technical{}, errors.New("not a video")
}

type noDownloads struct{}

func (noDownloads) Arrivals(context.Context) (acquisition.Arrivals, error) {
	return acquisition.Arrivals{}, nil
}
func (noDownloads) Concealment(context.Context) (acquisition.Concealment, error) {
	return acquisition.Concealment{}, nil
}

// Live adds what only makes sense while something answers: connections, what lies in the
// download folder, what was compared, changed and found. Seed has to be done, with the same
// folder for the media. Requests have to be answered by Offline by now.
func Live(ctx context.Context, st *store.Store, dataDir, mediaDir string, sabnzbd, prowlarr config.ServiceSettings) error {
	cfg, err := config.Load(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = cfg.Close() }()
	settings := cfg.Get()
	settings.TMDB = config.TMDBSettings{APIKey: "invented", Language: "en-US", Region: Region, RegionConfirmed: Region}
	settings.Downloads.SABnzbd, settings.Downloads.Prowlarr = sabnzbd, prowlarr
	settings.Downloads.Survey = config.SurveySettings{Enabled: true, PerDay: 20}
	if err := cfg.Save(settings); err != nil {
		return err
	}
	list, err := everyTitle(ctx, st)
	if err != nil {
		return err
	}
	for _, t := range list {
		t.Poster = posterPath(t.Kind, t.TMDBID)
		if err := st.SaveTitle(ctx, t); err != nil {
			return err
		}
	}
	for _, step := range []func(context.Context, *store.Store) error{drawSuggestions, compared, changed, surveyed, gaps, measured, longAgo} {
		if err := step(ctx, st); err != nil {
			return err
		}
	}
	return lookAtArrivals(ctx, cfg, st, mediaDir)
}

func drawSuggestions(ctx context.Context, st *store.Store) error {
	u, err := st.UserByEmail(ctx, "user@example.com")
	if err != nil {
		return err
	}
	return seedSuggestions(ctx, st, u.ID, func(s *planning.Suggested) { s.Poster = posterPath(s.Kind, s.TMDBID) })
}

// lookAtArrivals does what the running application would do within a few minutes.
func lookAtArrivals(ctx context.Context, cfg *config.Manager, st *store.Store, mediaDir string) error {
	for _, a := range arrivals() {
		if err := placeholder(filepath.Join(mediaDir, "downloads", filepath.FromSlash(a.path)), int64(a.size*gigabyte), seedChanged); err != nil {
			return err
		}
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	model, queue, reader := titles.New(cfg, st, quiet), tasks.New(st, cfg.Gate(), quiet), disk.New(mediaDir)
	language := ai.New(cfg, foundry.Identity{}, quiet)
	files := inventory.New(cfg, st, reader, Prober{}, model, library.New(cfg, st, model, quiet), language, queue, quiet, nil)
	effects := fileops.New(cfg)
	now := time.Now().Add(-time.Hour)
	sorter := sorting.New(sorting.Parts{Config: cfg, Store: st, Disk: reader, Files: files, Effects: effects, Changes: fileops.NewFiles(effects, st, mediaDir, queue, nil, quiet),
		Titles: model, Downloads: noDownloads{}, AI: language, Queue: queue, Log: quiet, Now: func() time.Time { return now }})
	if err := sorter.Look(ctx); err != nil {
		return err
	}
	now = time.Now() // nothing has changed for long enough
	return sorter.Look(ctx)
}

// compared says where another program has put files.
func compared(ctx context.Context, st *store.Store) error {
	folders, err := st.Folders(ctx)
	if err != nil {
		return err
	}
	var downloads int64
	for _, f := range folders {
		if f.Role == domain.RoleDownload {
			downloads = f.ID
		}
	}
	want := map[string][2]string{} // outcome and where it was found, by source
	var list []store.SortDecision
	add := func(source, target, found, outcome string, certain bool, note domain.StepNote) {
		title, _ := json.Marshal(note)
		source = "downloads/" + source
		want[source] = [2]string{outcome, found}
		confidence := 97
		if !certain {
			confidence = 71
		}
		list = append(list, store.SortDecision{FolderID: downloads, Item: strings.Split(source, "/")[1], Source: source, Size: 3 * gigabyte, ModTime: seedChanged.UnixNano(), Action: sorting.ActionMove, Target: target,
			Certain: certain, Confidence: confidence, Title: title})
	}
	for e := 1; e <= 6; e++ {
		at := fmt.Sprintf("series/Copper Sky/Season 01/Copper Sky S01E%02d.mkv", e)
		add(fmt.Sprintf("Copper.Sky.S01E%02d.1080p.WEB.x265-FAKE/copper.sky.mkv", e), at, at, sorting.OutcomeSame, true, domain.StepNote{TitleKind: media.MediaSeries, TMDBID: 412, Title: "Copper Sky", Season: 1, Episodes: []int{e}})
	}
	winterlight := domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 313, Title: "Winterlight", Year: 2011}
	add("Winterlight.2011.1080p.WEB.x265-FAKE/winterlight.mkv", "movies/Winterlight (2011)/Winterlight (2011).mkv", "movies/Winterlight (2011)/Winterlight (2011) 1080p.mkv", sorting.OutcomeName, true, winterlight)
	add("Rook.2010.720p.WEB.x264-FAKE/rook.mkv", "movies/Rook (2010)/Rook (2010).mkv", "movies/The Rook (2010)/The Rook (2010).mkv", sorting.OutcomeOther, false, domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 312, Title: "Rook", Year: 2010})
	if err := st.SaveDecisions(ctx, list); err != nil {
		return err
	}
	open, err := st.Decisions(ctx, true, true, 100)
	if err != nil {
		return err
	}
	for _, d := range open {
		if w, ok := want[d.Source]; ok {
			d.LeftAt, d.Outcome, d.Found = time.Now().Add(-26*time.Hour), w[0], w[1]
			if err := st.SettleDecision(ctx, d); err != nil {
				return err
			}
		}
	}
	return nil
}

// changed fills the journal of the last months.
func changed(ctx context.Context, st *store.Store) error {
	n := 0
	plan := func(kind domain.PlanKind, daysAgo int, steps ...domain.Step) error {
		n++
		at := time.Now().AddDate(0, 0, -daysAgo)
		p := domain.Plan{ID: fmt.Sprintf("demo%d", n), Kind: kind, ActorType: "user", Actor: "admin@example.com", CreatedAt: at}
		for _, v := range steps {
			v.Stamp.ModTime = at.UnixNano()
			p.Steps = append(p.Steps, v)
		}
		if err := st.AddPlan(ctx, p); err != nil {
			return err
		}
		if err := st.EndPlan(ctx, p.ID, domain.PlanDone, ""); err != nil {
			return err
		}
		stored, err := st.Plan(ctx, p.ID)
		if err != nil {
			return err
		}
		for _, v := range stored.Steps {
			v.State, v.StartedAt, v.FinishedAt = domain.StepDone, at, at.Add(time.Minute)
			if err := st.SaveStep(ctx, v); err != nil {
				return err
			}
		}
		return nil
	}
	size := func(gb float64) domain.Stamp { return domain.Stamp{Size: int64(gb * gigabyte)} }
	replaced := func(daysAgo int, folder, title string, id int64, year int, before, after float64) error {
		note := domain.StepNote{TitleKind: media.MediaMovie, TMDBID: id, Title: title, Year: year}
		name := fmt.Sprintf("%s (%d)", title, year)
		return plan(domain.PlanSort, daysAgo,
			domain.Step{Kind: domain.StepMove, Source: "downloads/" + folder + "/video.mkv", Target: "movies/" + name + "/" + name + " 1080p x265.mkv", Stamp: size(after), Needs: -1, Note: note},
			domain.Step{Kind: domain.StepDelete, Source: "movies/" + name + "/" + name + " 1080p.mkv", Stamp: size(before), Needs: 0, Note: note})
	}
	return errors.Join(
		replaced(96, "Winterlight.2011.1080p.WEB.x265-FAKE", "Winterlight", 313, 2011, 12.6, 4.4),
		replaced(71, "Pale.Horizon.2009.1080p.WEB.x265-FAKE", "Pale Horizon", 311, 2009, 17.8, 6.1),
		plan(domain.PlanVersions, 66, domain.Step{Kind: domain.StepDelete, Source: "movies/Rook (2010)/Rook (2010) Remux.mkv", Stamp: size(28.3), Needs: -1, Note: domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 312, Title: "Rook", Year: 2010}}),
		replaced(33, "The.Sixth.Harbour.2007.1080p.WEB.x265-FAKE", "The Sixth Harbour", 309, 2007, 9.9, 3.8),
		plan(domain.PlanVersions, 12, domain.Step{Kind: domain.StepDelete, Source: "series/Ashfall/Season 01/Ashfall S01E01 1080p.mkv", Stamp: size(3.1), Needs: -1, Note: domain.StepNote{TitleKind: media.MediaSeries, TMDBID: 406, Title: "Ashfall", Season: 1, Episodes: []int{1}}}),
		plan(domain.PlanDownload, 3, domain.Step{Kind: domain.StepDelete, Source: "downloads/Anvil.2008.TS.x264-FAKE/anvil.mkv", Stamp: size(1.4), Needs: -1, Note: domain.StepNote{TitleKind: media.MediaMovie, TMDBID: 310, Title: "Anvil", Year: 2008}}),
	)
}

// surveyed is what the scheduled search has found.
func surveyed(ctx context.Context, st *store.Store) error {
	for i, v := range []struct {
		kind   string
		id     int64
		season int
		name   string
		hits   map[string]float64
	}{
		{media.MediaMovie, 305, 0, "Kite Season", map[string]float64{"Kite.Season.2003.1080p.BluRay.x265-FAKE": 3.1, "Kite.Season.2003.2160p.WEB.HDR.x265-FAKE": 13.9}},
		{media.MediaMovie, 302, 0, "Midnight in Vienna", map[string]float64{"Midnight.in.Vienna.2000.German.1080p.WEB.x265-FAKE": 3.4}},
		{media.MediaMovie, 306, 0, "Glasshouse", map[string]float64{"Glasshouse.2004.German.DL.1080p.BluRay.x265-FAKE": 5.2}},
		{media.MediaMovie, 301, 0, "Tidewater", map[string]float64{"Tidewater.1999.German.DL.2160p.WEB.HDR.x265-FAKE": 15.6}},
	} {
		at := time.Now().Add(-time.Duration(i*5+2) * time.Hour)
		if err := st.SurveyAsked(ctx, v.kind, v.id, v.season, at); err != nil {
			return err
		}
		found := store.Surveyed{Kind: v.kind, TMDBID: v.id, Season: v.season, AskedAt: at, DoneAt: at.Add(time.Second), Names: []string{v.name}}
		for name, size := range v.hits {
			found.Hits = append(found.Hits, store.SurveyHit{Identity: name, Name: name, Indexer: "Example One", Size: int64(size * gigabyte), ByID: true, Published: at.AddDate(0, 0, -40)})
		}
		if err := st.SurveyDone(ctx, found); err != nil {
			return err
		}
	}
	return nil
}

// gaps is what nobody wants to hear about, and what the regular search has found for the rest.
func gaps(ctx context.Context, st *store.Store) error {
	admin, err := st.UserByEmail(ctx, "admin@example.com")
	if err != nil {
		return err
	}
	if err := st.HideGaps(ctx, []store.HiddenGap{
		{Kind: media.MediaSeries, TMDBID: 409, Season: 3, Episode: media.AllOf, Name: "Salt Flats", Reason: "Only available without German audio", UserID: admin.ID},
		{Kind: media.MediaSeries, TMDBID: 412, Season: 2, Episode: 7, Name: "Copper Sky", UserID: admin.ID},
	}); err != nil {
		return err
	}
	now := time.Now()
	hit := func(name string, size float64) store.Hit {
		return store.Hit{Identity: name, Name: name, IndexerID: 1, Indexer: "Example One", Size: int64(size * gigabyte), ByID: true, Published: now.AddDate(0, 0, -3), Link: "http://prowlarr.invalid/" + name}
	}
	if err := st.SetSearchTerm(ctx, media.MediaSeries, 403, false, "Papierlaternen", admin.ID); err != nil {
		return err
	}
	// It only came up because of the term somebody has chosen for this title.
	byTerm := hit("Papierlaternen.S05.German.1080p.WEB.x264-FAKE", 12.4)
	byTerm.ByID, byTerm.ByTerm = false, true
	for i, v := range []struct {
		title  media.Title
		season int
		found  map[int][]store.Hit
	}{
		{media.Title{Kind: media.MediaSeries, TMDBID: 406, Name: "Ashfall"}, 4, map[int][]store.Hit{
			5: {hit("Ashfall.S04E05.German.DL.1080p.WEB.x265-FAKE", 1.4), hit("Ashfall.S04E05.German.1080p.WEB.x264-FAKE", 2.6)},
			6: {hit("Ashfall.S04E06.German.DL.1080p.WEB.x265-FAKE", 1.3)},
		}},
		{media.Title{Kind: media.MediaMovie, TMDBID: 990001, Name: "Salt Roads", Year: now.Year()}, 0, map[int][]store.Hit{0: {hit("Salt.Roads.German.DL.1080p.WEB.x265-FAKE", 6.8)}}},
		{media.Title{Kind: media.MediaSeries, TMDBID: 415, Name: "Glass Cathedral"}, 5, map[int][]store.Hit{0: {hit("Glass.Cathedral.S05.German.DL.1080p.WEB.x265-FAKE", 9.7)}}},
		{media.Title{Kind: media.MediaSeries, TMDBID: 403, Name: "Paper Lanterns"}, 5, map[int][]store.Hit{0: {hit("Paper.Lanterns.S05.German.DL.1080p.WEB.x265-FAKE", 8.9), byTerm}}},
		{media.Title{Kind: media.MediaSeries, TMDBID: 400, Name: "Chronicles of the Deep"}, 2, nil},
	} {
		at := now.Add(-time.Duration(i*2+1) * time.Hour)
		if err := st.GapAsked(ctx, v.title.Kind, v.title.TMDBID, v.season, 0, at); err != nil {
			return err
		}
		var list []store.FoundGap
		for episode, hits := range v.found {
			list = append(list, store.FoundGap{Search: store.Search{Title: v.title, Scope: domain.Scope{Season: v.season, Episode: episode}, Names: []string{v.title.Name}, Report: []store.SearchStep{{Indexer: "Example One", ByID: true, Found: len(hits)}}}, Hits: hits})
			if v.title.TMDBID == 403 {
				list[len(list)-1].Asked = []string{"Papierlaternen S05"}
			}
		}
		if err := st.GapDone(ctx, store.GapSearch{Kind: v.title.Kind, TMDBID: v.title.TMDBID, Season: v.season, DoneAt: at.Add(time.Second), Tries: map[bool]int{true: 1}[len(list) == 0]}, nil, true, list); err != nil {
			return err
		}
	}
	return nil
}

// longAgo is what the administrator has seen on a media server, so that there is something to
// clean up. Somebody else still wants one of the titles, which is therefore missing in the list.
func longAgo(ctx context.Context, st *store.Store) error {
	admin, err := st.UserByEmail(ctx, "admin@example.com")
	if err != nil {
		return err
	}
	link := store.ServerLink{UserID: admin.ID, SourceID: "seed-a", External: "1", Name: "alex"}
	if err := st.SetServerLink(ctx, link); err != nil {
		return err
	}
	var list []store.ServerWatched
	for id, daysAgo := range map[int64]int{302: 290, 305: 410, 306: 230, 304: 20} {
		list = append(list, store.ServerWatched{Title: media.Title{Kind: media.MediaMovie, TMDBID: id}, Date: time.Now().AddDate(0, 0, -daysAgo).Format(time.DateOnly)})
	}
	_, err = st.ReplaceServerEvents(ctx, link, list, nil)
	return err
}

// measured is how the libraries grew: first as enhancer saw it, then measured by this application,
// with some days on which a drive was missing.
func measured(ctx context.Context, st *store.Store) error {
	folders, err := st.Folders(ctx)
	if err != nil {
		return err
	}
	today := time.Now()
	var before, own []store.SizePoint
	for _, f := range folders {
		if !f.Role.Library() {
			continue
		}
		size, err := st.FolderSize(ctx, f.ID)
		if err != nil {
			return err
		}
		age, switched := 430, 210 // days
		if f.AdminOnly {
			age, switched = 80, 80
		}
		for ago := age; ago >= 0; ago-- {
			if f.Role == domain.RoleSeries && ago > 41 && ago < 63 {
				continue // the drive was missing
			}
			// A little more every day, and much more once in a while.
			steps := float64(age-ago)*0.5 + float64((age-ago)/23*23)*0.5
			share := 0.55 + 0.45*steps/(float64(age)*0.5+float64(age/23*23)*0.5)
			p := store.SizePoint{Place: f.Path, Day: today.AddDate(0, 0, -ago).Format(time.DateOnly), Bytes: int64(share * float64(size.Bytes)), Files: size.Files}
			if ago > switched {
				p.Bytes = p.Bytes * 97 / 100 // it counts fewer kinds of files
				before = append(before, p)
				continue
			}
			p.Drive = "1:demo"
			p.Free, p.Capacity = sql.NullInt64{Int64: int64(38*gigabyte) + int64(1-share)*size.Bytes, Valid: true}, sql.NullInt64{Int64: 250 * gigabyte, Valid: true}
			own = append(own, p)
		}
	}
	saved := []store.ImportedSaving{
		{Key: "demo1", Place: "movies", Bytes: 7_730_000_000, At: today.AddDate(0, 0, -260)},
		{Key: "demo2", Place: "movies", Bytes: 4_190_000_000, At: today.AddDate(0, 0, -228)},
	}
	if _, _, err := st.ImportSizes(ctx, before, saved); err != nil {
		return err
	}
	return st.SaveSizes(ctx, own)
}
