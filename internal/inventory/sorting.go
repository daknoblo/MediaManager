package inventory

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/quality"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/titles"
)

// Recognition is what is known about a file that is not part of the library yet.
type Recognition struct {
	Name  domain.FileName
	Title *media.Title // nil if nothing fits
	// Doubt is why a person has to look at it, empty if everything is clear.
	Doubt string
	// Asked is false if TMDB could not be asked, so another attempt can help.
	Asked bool
}

// Recognize finds out which titles files of a folder belong to, from their names, the
// media servers and TMDB. Paths are relative to the folder. Nothing is stored about the
// files and none is opened, so it also works for files that are still being written.
func (s *Service) Recognize(ctx context.Context, folder domain.Folder, files []string) (map[string]Recognition, error) {
	settings := s.cfg.Get()
	servers, err := s.serverIndex(ctx, settings)
	if err != nil {
		return nil, err
	}
	out := map[string]Recognition{}
	var pending []*domain.File
	for _, at := range files {
		r := Recognition{Name: naming.Parse(folder.Role, at), Asked: true}
		r.Doubt = r.Name.Doubt
		if r.Name.Kind.Main() {
			pending = append(pending, &domain.File{Path: at, Name: r.Name})
		}
		out[at] = r
	}
	finders := s.finders(settings)
	for _, g := range groupByTitle(pending, nil) {
		title, reason, err := s.identify(ctx, settings, finders, servers, g)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		asked := err == nil
		if err != nil && !errors.Is(err, titles.ErrNotConfigured) {
			s.logFor(folder).Warn("titles of downloads could not be looked up", "err", err)
		}
		if title != nil {
			// Length, genres and seasons. Without them less is certain.
			_ = s.titles.Load(ctx, title.Kind, title.TMDBID)
			if known, err := s.titles.Lookup(ctx, title.Kind, title.TMDBID); err == nil && known != nil && known.Name != "" {
				title = known
			}
		}
		for _, f := range g.files {
			r := out[f.Path]
			r.Asked = asked
			if title != nil {
				r.Title = title
				if r.Doubt == domain.DoubtTitle {
					r.Doubt = ""
				}
			} else if r.Doubt == "" || r.Doubt == domain.DoubtTitle {
				r.Doubt = reason
			}
			out[f.Path] = r
		}
	}
	return out, nil
}

// Find looks for the one title with this name, as a language model may have read it.
func (s *Service) Find(ctx context.Context, kind, name string, year int) (*media.Title, error) {
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		return nil, titles.ErrNotConfigured
	}
	t, _, err := search(ctx, s.finders(settings), kind, name, year)
	if err != nil || t == nil {
		return nil, err
	}
	_ = s.titles.Load(ctx, t.Kind, t.TMDBID)
	if known, err := s.titles.Lookup(ctx, t.Kind, t.TMDBID); err == nil && known != nil && known.Name != "" {
		return known, nil
	}
	return t, nil
}

// Lookup searches titles for a person who wants to choose one.
func (s *Service) Lookup(ctx context.Context, actor domain.Actor, kind, query string, year int) ([]Candidate, error) {
	if !actor.Can(domain.Sort) {
		return nil, domain.ErrForbidden
	}
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 200 {
		return nil, ErrInvalid
	}
	settings := s.cfg.Get()
	if settings.TMDB.APIKey == "" {
		return nil, ErrNotConfigured
	}
	asking, done, err := s.titles.Personal(ctx, actor.UserID, 2)
	if err != nil {
		return nil, err
	}
	defer done()
	typ := media.Movie
	if kind == media.MediaSeries {
		typ = media.Series
	}
	results, err := s.finders(settings)[0].SearchTitles(asking, typ, query)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, titles.ErrBusy
	}
	return candidates(kind, results, year), nil
}

// Examine reads the technical data of one file below the root. An empty state means that
// it should be tried again.
func (s *Service) Examine(ctx context.Context, at string) (domain.Technical, domain.ProbeState) {
	if !s.probe.Available() {
		return domain.Technical{}, domain.ProbeFailed
	}
	file, _, err := s.disk.Open(ctx, at)
	if err != nil {
		return domain.Technical{}, domain.ProbeNone
	}
	tech, err := s.probe.Probe(ctx, file)
	disk.Close(file)
	switch {
	case err == nil:
		return tech, domain.ProbeOK
	case errors.Is(err, probe.ErrInvalid) && !disk.Transient(s.disk.Readable(ctx, at)), errors.Is(err, probe.ErrNoVideo), errors.Is(err, probe.ErrTool):
		return domain.Technical{}, domain.ProbeFailed
	default:
		return domain.Technical{}, domain.ProbeNone
	}
}

// Comparison says how two files with the same content compare.
type Comparison struct {
	Verdict string // of the new file, see below
	Blocked string // why they cannot be compared
	New     []quality.Note
	Old     []quality.Note
}

// Verdicts about a new file.
const (
	VerdictBetter  = "better"
	VerdictWorse   = "worse"
	VerdictEqual   = "equal"
	VerdictUnknown = "unknown"
)

// Compare judges a new file against one that is there, with the quality profile.
func (s *Service) Compare(ctx context.Context, fresh, old *domain.File) (Comparison, error) {
	profile, err := s.profile(ctx)
	if err != nil {
		return Comparison{}, err
	}
	g := profile.Suggest([]*domain.File{fresh, old})
	out := Comparison{Verdict: VerdictUnknown, Blocked: g.Blocked}
	for _, v := range g.Files {
		notes := append(append([]quality.Note{}, v.Notes...), v.Extra...)
		if v.File == fresh {
			out.New = notes
		} else {
			out.Old = notes
		}
	}
	switch {
	case g.Blocked != "" && g.Blocked != quality.BlockedProfile:
	case len(quality.Gains(fresh, []*domain.File{old})) == 0 && len(quality.Gains(old, []*domain.File{fresh})) == 0 && near(fresh.Size, old.Size):
		out.Verdict = VerdictEqual
	case g.Keep == fresh:
		out.Verdict = VerdictBetter
	case g.Keep == old:
		out.Verdict = VerdictWorse
	}
	return out, nil
}

func near(a, b int64) bool {
	small, large := min(a, b), max(a, b)
	return large-small <= large/50
}

// homeOf divides a path below the root into its media folder and the rest.
func homeOf(folders []domain.Folder, at string) (*domain.Folder, string) {
	for i, f := range folders {
		if rest, ok := strings.CutPrefix(at, f.Path+"/"); ok {
			return &folders[i], rest
		}
	}
	return nil, ""
}

// Changed passes a finished change of a file on to the inventory, so that nobody has to
// wait for the next scan.
func (s *Service) Changed(ctx context.Context, step domain.Step) error {
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return err
	}
	from, source := homeOf(folders, step.Source)
	switch {
	case from == nil || !naming.Video(path.Base(step.Source)):
		return nil
	case step.Kind == domain.StepDelete:
		if err := s.store.FileGone(ctx, from.ID, source); err != nil {
			return err
		}
	case step.Kind == domain.StepMove:
		to, target := homeOf(folders, step.Target)
		if to == nil {
			return nil
		}
		name := naming.Parse(to.Role, target)
		m := store.MovedFile{From: from.ID, Source: source, To: to.ID, Target: target, Size: step.Stamp.Size, ModTime: step.Stamp.ModTime, Name: name, Parser: naming.Version}
		if n := step.Note; n.TMDBID > 0 && name.Kind.Main() {
			m.Tech, m.Probe = n.Tech, probe.Version
			m.Title = &media.Title{Kind: n.TitleKind, TMDBID: n.TMDBID, Name: n.Title, Year: n.Year}
			m.Season, m.Episodes, m.Match = n.Season, n.Episodes, domain.FileFound
			if n.ByPerson {
				m.Match = domain.FileManual
			}
		}
		if err := s.store.FileMoved(ctx, m); err != nil {
			return err
		}
	default:
		return nil
	}
	s.forget()
	return s.publish(ctx)
}
