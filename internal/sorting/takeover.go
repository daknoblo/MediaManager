package sorting

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// Takeover is what can be taken over from a copy of the database of AutoFileMover.
type Takeover struct {
	ID        string
	Prefix    string // where AutoFileMover saw the media
	Threshold int    // 0 if there is none
	Ignore    []string
	Context   string
	Notes     []TakenNote
	Folders   []TakenFolder
}

// TakenNote is a note about a folder.
type TakenNote struct {
	Path    string // below the root
	Note    string
	Old     string // what MediaManager has at the moment
	Outside string // the path if it is not below the prefix, such a note is left out
}

// TakenFolder is a folder AutoFileMover works with. It is only shown: folders are chosen
// in MediaManager.
type TakenFolder struct {
	Path string
	Role domain.FolderRole
	Now  domain.FolderRole // what it is in MediaManager, empty if it is no media folder
}

type takeover struct {
	Takeover
	by string
	at time.Time
}

const (
	takeoverAge  = 30 * time.Minute
	mostNote     = 2000
	mostNotes    = 5000
	afmThreshold = "threshold"
	afmIgnore    = "ignore_patterns"
	afmContext   = "ai_context"
)

// roles translates the kinds of libraries.
var roles = map[string]domain.FolderRole{"movie": domain.RoleMovies, "series": domain.RoleSeries, "documentary": domain.RoleDocs}

// below turns a path of AutoFileMover into one below the root.
func below(prefix, at string) (string, bool) {
	at = path.Clean(strings.ReplaceAll(at, `\`, "/"))
	rest, ok := strings.CutPrefix(at, strings.TrimSuffix(path.Clean(prefix), "/")+"/")
	if !ok || !disk.Valid(rest) {
		return "", false
	}
	return rest, true
}

// PreviewTakeover reads a copy of the database, with its -wal file if there is one, and
// shows what would be taken over. Nothing is stored yet.
func (s *Service) PreviewTakeover(ctx context.Context, actor domain.Actor, data, wal []byte, prefix string) (Takeover, error) {
	if !actor.Administrator() {
		return Takeover{}, domain.ErrForbidden
	}
	if prefix = strings.TrimSpace(prefix); prefix == "" || !path.IsAbs(prefix) {
		return Takeover{}, ErrInvalid
	}
	raw, err := s.store.ReadAutoFileMover(ctx, data, wal)
	if err != nil {
		return Takeover{}, fmt.Errorf("%w: %w", ErrForeign, err)
	}
	out := Takeover{ID: strings.ToLower(rand.Text()), Prefix: prefix}
	if v, err := strconv.ParseFloat(raw.Settings[afmThreshold], 64); err == nil && v > 0 && v <= 1 {
		out.Threshold = max(LeastThreshold, min(100, int(v*100+0.5)))
	}
	for _, p := range strings.FieldsFunc(raw.Settings[afmIgnore], func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if p = strings.TrimSpace(p); p != "" && len(out.Ignore) < mostPatterns {
			out.Ignore = append(out.Ignore, p)
		}
	}
	if text := strings.TrimSpace(raw.Settings[afmContext]); len(text) <= mostText {
		out.Context = text
	}
	notes, err := s.store.FolderNotes(ctx)
	if err != nil {
		return Takeover{}, err
	}
	for _, at := range slices.Sorted(maps.Keys(raw.Notes)) {
		note := strings.TrimSpace(raw.Notes[at])
		if note == "" || len(out.Notes) >= mostNotes {
			continue
		}
		if r := []rune(note); len(r) > mostNote {
			note = string(r[:mostNote])
		}
		rel, ok := below(prefix, at)
		if !ok {
			out.Notes = append(out.Notes, TakenNote{Outside: at, Note: note})
			continue
		}
		out.Notes = append(out.Notes, TakenNote{Path: rel, Note: note, Old: notes[rel]})
	}
	folders, err := s.store.Folders(ctx)
	if err != nil {
		return Takeover{}, err
	}
	add := func(at string, role domain.FolderRole) {
		rel, ok := below(prefix, at)
		if !ok {
			return
		}
		f := TakenFolder{Path: rel, Role: role}
		for _, known := range folders {
			if known.Path == rel {
				f.Now = known.Role
			}
		}
		out.Folders = append(out.Folders, f)
	}
	for _, at := range raw.Sources {
		add(at, domain.RoleDownload)
	}
	for _, at := range slices.Sorted(maps.Keys(raw.Libraries)) {
		if role := roles[raw.Libraries[at]]; role != "" {
			add(at, role)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.imports, func(_ string, t takeover) bool { return s.now().Sub(t.at) > takeoverAge })
	if len(s.imports) >= 8 {
		clear(s.imports)
	}
	s.imports[out.ID] = takeover{Takeover: out, by: actor.Key(), at: s.now()}
	return out, nil
}

// TakeoverChoice says which parts are taken over.
type TakeoverChoice struct {
	Threshold bool
	Ignore    bool // added to the patterns there are
	Context   bool
	Notes     bool // replaces notes about the same folder
}

// ApplyTakeover stores what a preview has shown. Whether anything is sorted without
// asking is never taken over.
func (s *Service) ApplyTakeover(ctx context.Context, actor domain.Actor, id string, c TakeoverChoice) (Takeover, error) {
	if !actor.Administrator() {
		return Takeover{}, domain.ErrForbidden
	}
	s.mu.Lock()
	t, ok := s.imports[id]
	s.mu.Unlock()
	if !ok || t.by != actor.Key() || s.now().Sub(t.at) > takeoverAge {
		return Takeover{}, domain.ErrNotFound
	}
	v, err := s.Settings(ctx)
	if err != nil {
		return Takeover{}, err
	}
	if c.Threshold && t.Threshold > 0 {
		v.Threshold = t.Threshold
	}
	if c.Ignore {
		for _, p := range t.Ignore {
			if !slices.Contains(v.Ignore, p) {
				v.Ignore = append(v.Ignore, p)
			}
		}
	}
	if c.Context && t.Context != "" {
		v.Context = t.Context
	}
	if err := s.SetSettings(ctx, actor, v); err != nil {
		return Takeover{}, err
	}
	if c.Notes {
		notes := map[string]string{}
		for _, n := range t.Notes {
			if n.Path != "" {
				notes[n.Path] = n.Note
			}
		}
		if err := s.store.SetFolderNotes(ctx, notes); err != nil {
			return Takeover{}, err
		}
	}
	s.mu.Lock()
	delete(s.imports, id)
	s.mu.Unlock()
	return t.Takeover, nil
}

// FolderNote is a note about a folder below the root.
type FolderNote struct {
	Path string
	Note string
}

// Notes returns the notes about folders for administrators.
func (s *Service) Notes(ctx context.Context, actor domain.Actor) ([]FolderNote, error) {
	if !actor.Administrator() {
		return nil, domain.ErrForbidden
	}
	notes, err := s.store.FolderNotes(ctx)
	if err != nil {
		return nil, err
	}
	var out []FolderNote
	for _, at := range slices.Sorted(maps.Keys(notes)) {
		out = append(out, FolderNote{at, notes[at]})
	}
	return out, nil
}

// SetNote changes the note about a folder. An empty one removes it.
func (s *Service) SetNote(ctx context.Context, actor domain.Actor, at, note string) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	at, note = strings.Trim(strings.TrimSpace(at), "/"), strings.TrimSpace(note)
	if !disk.Valid(at) || len(note) > 4*mostNote || len(at) > 1000 {
		return ErrInvalid
	}
	return s.store.SetFolderNotes(ctx, map[string]string{at: note})
}
