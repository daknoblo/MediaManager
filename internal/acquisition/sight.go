package acquisition

import (
	"context"
	"slices"

	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// sight decides what one actor may know about searches, downloads and jobs.
type sight struct {
	all    bool // administrators
	actor  domain.Actor
	hidden inventory.Hidden
	root   string
}

func (s *Service) sight(ctx context.Context, actor domain.Actor) (sight, error) {
	v := sight{all: actor.Administrator(), actor: actor}
	if v.all {
		return v, nil
	}
	v.root = s.files.Root()
	var err error
	v.hidden, err = s.files.Hidden(ctx)
	return v, err
}

// concealed reports whether a title only exists where others may not look.
func (s *Service) concealed(ctx context.Context, title string) (bool, error) {
	hidden, err := s.files.Hidden(ctx)
	return hidden.Titles[title], err
}

// own reports whether the actor has asked for something. To a program that is only what it
// asked for itself: what its owner did can lead to folders that are out of its reach.
func (v sight) own(user int64, agent string) bool {
	return user > 0 && user == v.actor.UserID && (v.actor.Type != domain.ActorAgent || (agent != "" && agent == v.actor.Agent()))
}

// about reports whether the actor may know that somebody deals with a title. Wishes
// are made by people who cannot see what is hidden, and gaps are those everybody sees, so
// they give nothing away.
func (v sight) about(title media.Title, concealed bool, origin string, user int64, agent string) bool {
	if v.all {
		return true
	}
	return !concealed && (!v.hidden.Titles[title.Key()] || origin == domain.OriginWish || origin == domain.OriginGap || v.own(user, agent))
}

func (v sight) search(q store.Search) bool {
	return v.about(q.Title, q.Concealed, q.Origin, q.UserID, q.Agent)
}

// shown returns a download the way the actor may know it. That other jobs come first is
// only true for what somebody else must not hear about, so it looks like any waiting.
func (v sight) shown(d store.Download) store.Download {
	if !v.all && d.Problem == domain.ProblemBusy {
		d.Problem = ""
	}
	return d
}

// visible returns the downloads the actor may know about.
func (v sight) visible(list []store.Download) []store.Download {
	var out []store.Download
	for _, d := range list {
		if v.download(d) {
			out = append(out, v.shown(d))
		}
	}
	return out
}

func (v sight) download(d store.Download) bool {
	return v.about(d.Title, d.Concealed, d.Origin, d.UserID, d.Agent) && v.place(d.Storage)
}

// place reports whether the actor may know what is in a directory of SABnzbd.
func (v sight) place(dir string) bool {
	if v.all || dir == "" {
		return true
	}
	if at, ok := target(v.root, dir); ok {
		return !v.hidden.Inside(at)
	}
	// SABnzbd may see the same folders under another path.
	return !v.hidden.Named(dir)
}

// category reports whether the actor may know what belongs to a category. Nobody can
// say where jobs of an unknown one will end up.
func (v sight) category(setup sabnzbd.Setup, name string) bool {
	if v.all {
		return true
	}
	if _, known := setup.Find(name); !known && name != "" && len(setup.Categories) > 0 {
		return false
	}
	return v.place(setup.Folder(name))
}

// searchFor returns a search somebody may use. What is hidden does not exist.
func (s *Service) searchFor(ctx context.Context, actor domain.Actor, id int64) (store.Search, error) {
	if !actor.Can(domain.Download) {
		return store.Search{}, domain.ErrForbidden
	}
	q, err := s.store.Search(ctx, id)
	if err != nil {
		return q, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return q, err
	}
	if !see.search(q) {
		return store.Search{}, domain.ErrNotFound
	}
	return q, nil
}

// downloadFor returns a download somebody may see.
func (s *Service) downloadFor(ctx context.Context, actor domain.Actor, id int64) (store.Download, error) {
	if !actor.Can(domain.LibraryView) {
		return store.Download{}, domain.ErrForbidden
	}
	d, err := s.store.Download(ctx, id)
	if err != nil {
		return d, err
	}
	see, err := s.sight(ctx, actor)
	if err != nil {
		return d, err
	}
	if !see.download(d) {
		return store.Download{}, domain.ErrNotFound
	}
	return see.shown(d), nil
}

// present returns the files somebody may see that a release would compete with: one
// file, or for each episode of the scope the version that would stay.
func (s *Service) present(ctx context.Context, actor domain.Actor, kind string, id int64, scope domain.Scope, file int64) ([]*domain.File, error) {
	if !actor.Can(domain.LibraryView) {
		return nil, domain.ErrForbidden
	}
	of, err := s.files.OfTitle(ctx, actor, kind, id)
	if err != nil {
		return nil, err
	}
	stays := map[int64]bool{}
	grouped := map[int64]bool{}
	for _, g := range of.Groups {
		keep := g.Keep
		if keep == nil && len(g.Files) > 0 {
			keep = g.Files[0].File
			for _, f := range g.Files {
				if f.File.Tech.Lines() > keep.Tech.Lines() {
					keep = f.File
				}
			}
		}
		for _, f := range g.Files {
			grouped[f.File.ID] = true
		}
		if keep != nil {
			stays[keep.ID] = true
		}
	}
	var out []*domain.File
	for _, r := range of.Rows {
		if file != 0 {
			if r.ID == file {
				return []*domain.File{r.File}, nil
			}
			continue
		}
		if r.Aside != "" || (grouped[r.ID] && !stays[r.ID]) {
			continue
		}
		if kind == media.MediaSeries && !scope.All() {
			if r.Season != scope.Season || (scope.Episode > 0 && !slices.Contains(r.Episodes, scope.Episode)) {
				continue
			}
		}
		out = append(out, r.File)
	}
	return out, nil
}
