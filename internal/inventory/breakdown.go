package inventory

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// None stands for files that lack a property, in filters and in numbers.
const None = "-"

// Share is how many files have a property and how large they are. Value is what FileQuery
// takes, so that a number always leads to its files.
type Share struct {
	Value string
	Files int
	Bytes int64
}

// TitleSize is how much space a title takes.
type TitleSize struct {
	Kind   string
	TMDBID int64
	Name   string
	Year   int
	Hidden bool // at least one of its files is hidden from others
	Share
}

// Breakdown is what the libraries of somebody consist of. Downloads are no part of it: they are
// on their way, and some of them may be a secret.
type Breakdown struct {
	Files     int
	Bytes     int64
	Folders   []FolderState
	Lines     []Share
	Codecs    []Share
	Ranges    []Share
	Languages []Share // a file counts for each of its languages
	Titles    []TitleSize
}

// Breakdown adds up the files of the libraries somebody may see. At most titles of the largest
// ones are named.
func (s *Service) Breakdown(ctx context.Context, actor domain.Actor, titles int) (Breakdown, error) {
	if !actor.Can(domain.LibraryView) {
		return Breakdown{}, domain.ErrForbidden
	}
	v, err := s.view(ctx, actor)
	if err != nil {
		return Breakdown{}, err
	}
	folders, err := s.folderStates(ctx, actor)
	if err != nil {
		return Breakdown{}, err
	}
	out := Breakdown{Folders: slices.DeleteFunc(folders, func(f FolderState) bool { return !f.Role.Library() })}
	lines, codecs, ranges, languages := tally{}, tally{}, tally{}, tally{}
	for _, f := range v.files {
		if !f.Role.Library() {
			continue
		}
		out.Files++
		out.Bytes += f.Size
		lines.add(linesOf(f), f.Size)
		codecs.add(cmp.Or(f.Tech.Codec, None), f.Size)
		ranges.add(cmp.Or(f.Tech.Range, None), f.Size)
		for _, l := range languagesOf(f) {
			languages.add(l, f.Size)
		}
	}
	out.Lines, out.Codecs, out.Ranges, out.Languages = lines.list(), codecs.list(), ranges.list(), languages.list()
	for _, files := range v.titles {
		t := TitleSize{Kind: files[0].TitleKind, TMDBID: files[0].TMDBID, Name: files[0].TitleName, Year: files[0].TitleYear}
		for _, f := range files {
			if f.Role.Library() {
				t.Files++
				t.Bytes += f.Size
				t.Hidden = t.Hidden || f.AdminOnly
			}
		}
		if t.Files > 0 {
			out.Titles = append(out.Titles, t)
		}
	}
	slices.SortFunc(out.Titles, func(a, b TitleSize) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), strings.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.TMDBID, b.TMDBID))
	})
	out.Titles = out.Titles[:min(len(out.Titles), titles)]
	return out, nil
}

type tally map[string]*Share

func (t tally) add(value string, bytes int64) {
	s := t[value]
	if s == nil {
		s = &Share{Value: value}
		t[value] = s
	}
	s.Files++
	s.Bytes += bytes
}

// list returns the largest first and what nothing is known about at the end.
func (t tally) list() []Share {
	var out []Share
	for _, s := range t {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Share) int {
		if (a.Value == None) != (b.Value == None) {
			if a.Value == None {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), strings.Compare(a.Value, b.Value))
	})
	return out
}

// linesOf returns the class of the resolution.
func linesOf(f *domain.File) string {
	if c := Class(f.Tech.Lines()); c > 0 {
		return strconv.Itoa(c)
	}
	return None
}

// languagesOf returns each language somebody speaks in a file once.
func languagesOf(f *domain.File) []string {
	var out []string
	for _, a := range f.Tech.Audio {
		if a.Language != "" && !slices.Contains(out, a.Language) {
			out = append(out, a.Language)
		}
	}
	if len(out) == 0 {
		out = []string{None}
	}
	return out
}

// Format returns the kind of container a file says it is, by the end of its name.
func Format(f *domain.File) string {
	return cmp.Or(strings.ToLower(strings.TrimPrefix(path.Ext(f.Path), ".")), None)
}

// matches reports whether a file has one of the values of each property that is asked for.
func (q FileQuery) matches(f *domain.File) bool {
	any := func(wanted []string, has ...string) bool {
		return len(wanted) == 0 || slices.ContainsFunc(has, func(v string) bool { return slices.Contains(wanted, v) })
	}
	return (len(q.Folders) == 0 || slices.Contains(q.Folders, f.FolderID)) && (!q.Library || f.Role.Library()) &&
		any(q.Lines, linesOf(f)) && any(q.Codecs, cmp.Or(f.Tech.Codec, None)) && any(q.Ranges, cmp.Or(f.Tech.Range, None)) && any(q.Formats, Format(f)) &&
		any(q.Languages, languagesOf(f)...) && f.Size >= q.Least && (q.Most == 0 || f.Size <= q.Most)
}

// WithAlternatives tells which files the indexers have something better or smaller for, as far
// as somebody may know.
func (s *Service) WithAlternatives(known func(ctx context.Context, actor domain.Actor) (map[int64]bool, error)) {
	s.alternatives = known
}

// OnRead is called after a folder was read completely, even if its files are still examined.
func (s *Service) OnRead(fn func(ctx context.Context, folder int64)) { s.read = fn }

// Reading returns the folder that is being read, or 0.
func (s *Service) Reading() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.progress == nil {
		return 0
	}
	return s.progress.Folder.ID
}

// Every returns the time between two scans, or 0 if somebody starts them.
func (s *Service) Every(ctx context.Context) (time.Duration, error) {
	hours, err := s.interval(ctx)
	return time.Duration(hours) * time.Hour, err
}
