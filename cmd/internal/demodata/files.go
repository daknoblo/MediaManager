package demodata

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/foundry"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
	"github.com/daknoblo/MediaManager/internal/titles"
)

const gigabyte = 1 << 30

// seedChanged is when every invented file was written.
var seedChanged = time.Date(2026, 1, 15, 20, 0, 0, 0, time.UTC)

// seedFile is an invented file and what it is supposed to be.
type seedFile struct {
	path     string
	size     float64 // gigabytes
	kind     string
	id       int64
	reason   string // why it is unclear
	tech     domain.Technical
	problem  string // why it could not be examined
	untested bool
}

type seedFolder struct {
	domain.Folder
	files []seedFile
}

func video(minutes float64, width, height int, codec, dynamic string, bits int, audio []domain.Track, subtitles ...string) domain.Technical {
	t := domain.Technical{Duration: minutes * 60, Width: width, Height: height, Codec: codec, Range: dynamic, BitDepth: bits, FPS: 23.976, Audio: audio}
	for _, language := range subtitles {
		t.Subtitles = append(t.Subtitles, domain.Track{Codec: "subrip", Language: language})
	}
	return t
}

func seedFolders() []seedFolder {
	surround := domain.Track{Codec: "eac3", Language: "en", Channels: 6, Layout: "5.1", Bitrate: 640_000}
	german := domain.Track{Codec: "ac3", Language: "de", Channels: 6, Layout: "5.1", Bitrate: 448_000}
	atmos := domain.Track{Codec: "truehd", Language: "en", Channels: 8, Layout: "7.1", Atmos: true}
	stereo := domain.Track{Codec: "aac", Language: "en", Channels: 2, Layout: "stereo", Bitrate: 160_000}
	hd := func(minutes float64, audio ...domain.Track) domain.Technical {
		return video(minutes, 1920, 1080, "h264", domain.RangeSDR, 8, audio, "en")
	}
	small := func(minutes float64, audio ...domain.Track) domain.Technical {
		return video(minutes, 1920, 1080, "hevc", domain.RangeSDR, 10, audio, "en", "de")
	}
	movies := []seedFile{
		{path: "The Cartographer (1998)/The Cartographer (1998) 2160p Bluray Remux.mkv", size: 58.4, kind: media.MediaMovie, id: 300, tech: video(92, 3840, 2160, "hevc", domain.RangeDV, 10, []domain.Track{atmos, german}, "en", "de", "fr")},
		{path: "The Cartographer (1998)/The Cartographer (1998) 2160p WEB-DL.mkv", size: 14.2, kind: media.MediaMovie, id: 300, tech: video(92, 3840, 2076, "hevc", domain.RangePQ, 10, []domain.Track{surround, german}, "en", "de")},
		{path: "The Cartographer (1998)/The Cartographer (1998) 1080p.mkv", size: 9.1, kind: media.MediaMovie, id: 300, tech: hd(92, surround)},
		{path: "The Cartographer (1998)/The Cartographer (1998) sample.mkv", size: 0.05, tech: hd(1, surround)},
		{path: "The Cartographer (1998)/trailers/Trailer.mp4", size: 0.09, tech: hd(2, stereo)},
		{path: "Tidewater (1999)/Tidewater.1999.1080p.BluRay.x264.mkv", size: 11.7, kind: media.MediaMovie, id: 301, tech: hd(93, surround, german)},
		{path: "Tidewater (1999)/Tidewater.1999.1080p.WEB.x265.mkv", size: 4.3, kind: media.MediaMovie, id: 301, tech: small(93, surround, german)},
		{path: "Midnight in Vienna (2000)/Midnight in Vienna (2000).mkv", size: 7.9, kind: media.MediaMovie, id: 302, tech: hd(94, german)},
		{path: "Midnight in Vienna (2000)/Midnight in Vienna (2000) Director's Cut.mkv", size: 8.8, kind: media.MediaMovie, id: 302, tech: hd(121, german)},
		{path: "Salt & Static (2001)/Salt & Static (2001) CD1.avi", size: 0.7, kind: media.MediaMovie, id: 303, tech: video(48, 720, 400, "mpeg4", domain.RangeSDR, 8, []domain.Track{stereo})},
		{path: "Salt & Static (2001)/Salt & Static (2001) CD2.avi", size: 0.7, kind: media.MediaMovie, id: 303, tech: video(47, 720, 400, "mpeg4", domain.RangeSDR, 8, []domain.Track{stereo})},
		{path: "Kite Season (2003)/Kite Season (2003).mkv", size: 6.4, kind: media.MediaMovie, id: 305, tech: hd(97, surround)},
		{path: "Glasshouse (2004)/Glasshouse (2004) 720p.mkv", size: 3.2, kind: media.MediaMovie, id: 306, tech: video(98, 1280, 720, "h264", domain.RangeSDR, 8, []domain.Track{stereo})},
		{path: "Glasshouse (2004)/Glasshouse (2004) DVD.mkv", size: 2.9, kind: media.MediaMovie, id: 306, tech: video(112, 720, 576, "mpeg2video", domain.RangeSDR, 8, []domain.Track{german})},
		{path: "The Ninth Orchard (2019).mkv", size: 5.6, kind: media.MediaMovie, id: 980002, tech: small(101, surround)},
		{path: "Northbound (2005)/Northbound (2005).mkv", size: 5.1, kind: media.MediaMovie, id: 307, problem: "invalid"},
		{path: "holiday-edit-final.mkv", size: 1.4, reason: domain.DoubtUnknown, tech: hd(38, stereo)},
		{path: "Harbour (2013).mkv", size: 4.4, reason: domain.DoubtAmbiguous, tech: hd(104, surround)},
	}
	var series []seedFile
	for _, name := range []string{"01", "02", "03", "04", "05-E06", "07", "08"} {
		file := "Chronicles of the Deep/Season 1/Chronicles of the Deep S01E" + name
		series = append(series, seedFile{path: file + " 1080p.mkv", size: 2.6, kind: media.MediaSeries, id: 400, tech: hd(42, surround, german)})
		if name == "01" || name == "02" {
			series = append(series, seedFile{path: file + " 1080p x265.mkv", size: 0.9, kind: media.MediaSeries, id: 400, tech: small(42, surround)})
		}
	}
	series = append(series,
		seedFile{path: "Chronicles of the Deep/Specials/Chronicles of the Deep S00E01.mkv", size: 0.8, kind: media.MediaSeries, id: 400, tech: hd(21, surround)},
		seedFile{path: "Neon Harbour/Season 01/Neon Harbour S01E01.mkv", size: 1.9, kind: media.MediaSeries, id: 401, untested: true},
		seedFile{path: "Neon Harbour/Season 01/Neon Harbour - 2024-03-04.mkv", size: 1.8, reason: domain.DoubtDate, untested: true})
	return []seedFolder{
		{domain.Folder{Path: "movies", Role: domain.RoleMovies}, movies},
		{domain.Folder{Path: "series", Role: domain.RoleSeries}, series},
		{domain.Folder{Path: "documentaries", Role: domain.RoleDocs}, []seedFile{
			{path: "Harbour Lights/Season 01/Harbour Lights - Arrival.mkv", size: 1.4, reason: domain.DoubtUnknown, tech: hd(44, german)},
			{path: "Tidal Marshes/Season 01/Tidal Marshes 1 - Spring.mkv", size: 1.5, reason: domain.DoubtUnknown, tech: hd(52, german)},
			{path: "Tidal Marshes/Season 01/Tidal Marshes 2 - Storm.mkv", size: 1.6, reason: domain.DoubtUnknown, tech: hd(51, german)}}},
		{domain.Folder{Path: "downloads", Role: domain.RoleDownload}, []seedFile{
			{path: "Anvil.2008.1080p.WEB.x264-GROUP/anvil.mkv", size: 5.5, kind: media.MediaMovie, id: 310, tech: hd(102, surround)}}},
		{domain.Folder{Path: "archive", Role: domain.RoleMovies, AdminOnly: true}, []seedFile{
			{path: "Foxglove (2006).mkv", size: 8.1, kind: media.MediaMovie, id: 308, tech: hd(100, surround)}}},
		{domain.Folder{Path: "private", Role: domain.RoleOther, AdminOnly: true}, []seedFile{
			{path: "2021/Garden.mp4", size: 1.1, tech: video(12, 3840, 2160, "h264", domain.RangeSDR, 8, []domain.Track{stereo})}}},
	}
}

// seedFiles stores invented files as if a scan had found them. With a directory it
// also creates them, empty but with the right size and time, so that a scan of
// that directory agrees.
func seedFiles(ctx context.Context, st *store.Store, path, mediaDir string) error {
	changed := seedChanged
	for _, f := range seedFolders() {
		folder, list := f.Folder, f.files
		id, err := st.AddFolder(ctx, folder, func([]domain.Folder) error { return nil })
		if err != nil {
			return err
		}
		folder.ID = id
		var seen []store.SeenFile
		for _, f := range list {
			name := naming.Parse(folder.Role, f.path)
			seen = append(seen, store.SeenFile{Path: f.path, Size: int64(f.size * gigabyte), ModTime: changed.UnixNano(), Name: &name})
			if mediaDir == "" {
				continue
			}
			if err := placeholder(filepath.Join(mediaDir, folder.Path, filepath.FromSlash(f.path)), int64(f.size*gigabyte), changed); err != nil {
				return err
			}
		}
		if err := st.SaveSeen(ctx, folder, naming.Version, seen); err != nil {
			return err
		}
		known, err := st.KnownFiles(ctx, id)
		if err != nil {
			return err
		}
		for _, f := range list {
			k := known[f.path]
			if f.id != 0 || f.reason != "" {
				var title *media.Title
				if f.id != 0 {
					title = &media.Title{Kind: f.kind, TMDBID: f.id}
				}
				if err := st.AssignFound(ctx, []int64{k.ID}, title, f.reason); err != nil {
					return err
				}
			}
			if f.untested {
				continue
			}
			state := domain.ProbeOK
			if f.problem != "" {
				state = domain.ProbeFailed
			} else {
				f.tech.Bitrate = int64(float64(k.Size) * 8 / f.tech.Duration)
			}
			if err := st.SaveTechnical(ctx, store.Unexamined{ID: k.ID, Path: k.Path, Size: k.Size, ModTime: k.ModTime}, state, f.problem, probe.Version, f.tech); err != nil {
				return err
			}
		}
		if err := st.ConcludeScan(ctx, id, nil, nil, ""); err != nil {
			return err
		}
	}
	return publishFiles(ctx, st, path)
}

func placeholder(path string, size int64, changed time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Truncate(path, size); err != nil { // takes no space
		return err
	}
	return os.Chtimes(path, changed, changed)
}

// publishFiles tells the library about the files: a decision of a person does.
func publishFiles(ctx context.Context, st *store.Store, path string) error {
	cfg, err := config.Load(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = cfg.Close() }()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	model := titles.New(cfg, st, quiet)
	service := inventory.New(cfg, st, disk.New(filepath.Join(filepath.Dir(path), "none")), probe.New(), model, library.New(cfg, st, model, quiet),
		ai.New(cfg, foundry.Identity{}, quiet), tasks.New(st, cfg.Gate(), quiet), quiet, nil)
	files, err := st.Files(ctx)
	if err != nil {
		return err
	}
	// A title TMDB does not know, which somebody has named.
	for _, f := range files {
		if strings.HasPrefix(f.Path, "Tidal Marshes/") {
			if _, err := service.Assign(ctx, domain.SystemActor(), inventory.Decision{File: f.ID, Beside: true, Named: &inventory.Named{Kind: media.MediaSeries, Docs: true, Name: "Tidal Marshes", Year: 1987}}); err != nil {
				return err
			}
			break
		}
	}
	for _, f := range files {
		if f.TMDBID == 306 {
			if _, err := service.Assign(ctx, domain.SystemActor(), inventory.Decision{File: f.ID, Kind: f.TitleKind, TMDBID: f.TMDBID}); err != nil {
				return err
			}
			break
		}
	}
	return nil
}
