package sorting

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

// What a file of an entry is.
const (
	KindVideo   = "video"   // a movie or an episode
	KindSidecar = "sidecar" // belongs to a video of the same name
	KindExtra   = "extra"   // a trailer or a bonus
	KindRest    = "rest"    // worth nothing next to what it came with, see Rule
	KindArchive = "archive" // something is packed into it
	KindOther   = "other"
)

// What happens to a file.
const (
	ActionMove   = "move"
	ActionDelete = "delete"
	ActionKeep   = "keep" // it stays in the download folder
)

// Reasons why a person has to decide, or why something is less certain. Those of package
// domain about names are used as well.
const (
	WhyArchive  = "archive"  // something may not be unpacked
	WhyDisc     = "disc"     // the structure of a disc
	WhyNoVideo  = "noVideo"  // there is no movie or episode in it
	WhyFolder   = "folder"   // no media folder fits, or several do
	WhyClash    = "clash"    // the library has it already
	WhyTwice    = "twice"    // the entry has it more than once
	WhyFailed   = "failed"   // SABnzbd could not complete it
	WhyYear     = "year"     // there is no year in the name, and movies are made again
	WhyEpisode  = "noSuch"   // TMDB does not know an episode of this number
	WhyShort    = "short"    // much shorter than the title
	WhyLength   = "length"   // another length than the title
	WhyUnread   = "unread"   // the file could not be examined
	WhyPart     = "part"     // only a part of a movie
	WhyOther    = "otherOne" // the download was for another title
	WhyAI       = "ai"       // a language model recognized it
	WhyUnsure   = "unsure"   // not certain enough
	WhyProblem  = "problem"  // sorting did not work, see the plan
	WhySeveral  = "several"  // several titles, perhaps the folder of a whole category
	WhyOwn      = "own"      // TMDB does not know the title, so a person always decides
	WhyShared   = "shared"   // files of another title lie in the directory
	WhyHidden   = "hidden"   // only administrators know about it, and everybody could see the target
	WhyLeftover = "leftover" // sorted, but something stayed
)

// File is one file of an entry with what is known and planned about it.
type File struct {
	Listed
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Target string `json:"target,omitempty"` // below the root
	// Confidence is how certain that is, in percent.
	Confidence int    `json:"confidence"`
	Reason     string `json:"reason,omitempty"`
	Of         string `json:"of,omitempty"` // path of the video it belongs to
	Rule       string `json:"rule,omitempty"`

	Name      domain.FileName `json:"name,omitzero"`
	TitleKind string          `json:"titleKind,omitempty"`
	TMDBID    int64           `json:"tmdbId,omitempty"`
	Title     string          `json:"title,omitempty"`
	Original  string          `json:"original,omitempty"`
	Year      int             `json:"year,omitempty"`
	Poster    string          `json:"poster,omitempty"`
	Runtime   int             `json:"runtime,omitempty"`
	Season    int             `json:"season,omitempty"`
	Episodes  []int           `json:"episodes,omitempty"`
	ByPerson  bool            `json:"byPerson,omitempty"`
	Guessed   bool            `json:"guessed,omitempty"` // the title comes from a language model
	Unsure    bool            `json:"unsure,omitempty"`  // the best known one of several titles
	// Connected is set if a person named the title before it was connected with one of TMDB.
	Connected bool              `json:"connected,omitempty"`
	Tech      domain.Technical  `json:"tech,omitzero"`
	Probe     domain.ProbeState `json:"probe,omitempty"`

	Clashes []Clash `json:"-"`
	Clash   bool    `json:"clash,omitempty"`
	// Verdict says how the file compares with what the library has already, see
	// internal/quality. It is empty if there is nothing.
	Verdict string `json:"verdict,omitempty"`
}

// Known reports whether the title is known.
func (f File) Known() bool { return f.TMDBID != 0 }

// Own reports whether it is a title TMDB does not know.
func (f File) Own() bool { return media.Own(f.TMDBID) }

// Clash is a file of the library with the same content, or of the same name.
type Clash struct {
	File *domain.File // nil if only the name is taken
	Path string       // below the root
	inventory.Comparison
	SameName bool
	// Replaceable is false if the new file does not have everything the old one has.
	Covers      bool // the library has everything the new file has
	Replaceable bool
	// OtherYear is set if the names speak of different years: whatever the title, the two
	// are not the same then, and none is a reason for the other to go.
	OtherYear bool
	// Misplaced is set if it is not certain that both are the same title, such as when the old
	// file lies in the directory of another title than the one a
	// person assigned it to. It is no reason to delete anything either.
	Misplaced bool
}

// Proposal is what MediaManager thinks about an entry.
type Proposal struct {
	Files  []File `json:"files"`
	Reason string `json:"reason,omitempty"` // why a person has to decide
	Folder int64  `json:"folder,omitempty"`
	Dir    string `json:"dir,omitempty"` // of the title, inside the folder
	// Fresh is set if that directory does not exist yet.
	Fresh bool `json:"fresh,omitempty"`
	// Concealed says that something about it is for administrators only.
	Concealed bool    `json:"concealed,omitempty"`
	Lookup    bool    `json:"lookup,omitempty"` // TMDB did not answer
	AI        *Answer `json:"ai,omitempty"`
	// Parser is the version of what read the names.
	Parser int `json:"parser,omitempty"`
}

func (p Proposal) videos() []*File {
	var out []*File
	for i := range p.Files {
		if p.Files[i].Kind == KindVideo {
			out = append(out, &p.Files[i])
		}
	}
	return out
}

// known reports whether every video belongs to a title.
func (p Proposal) known() bool {
	return !slices.ContainsFunc(p.videos(), func(f *File) bool { return !f.Known() })
}

// Confidence is that of the least certain video.
func (p Proposal) Confidence() int {
	least := 100
	videos := p.videos()
	if len(videos) == 0 {
		return 0
	}
	for _, f := range videos {
		least = min(least, f.Confidence)
	}
	return least
}

// source is the path of a file below the root.
func source(item *store.IntakeItem, f File) string {
	return item.Folder + "/" + inFolder(item, f)
}

// inFolder is the path of a file inside its download folder.
func inFolder(item *store.IntakeItem, f File) string {
	if f.Path == "" {
		return item.Name
	}
	return item.Name + "/" + f.Path
}

func base(item *store.IntakeItem, f File) string { return path.Base(inFolder(item, f)) }

// Certainty of what a name says, before anything else speaks for or against it.
const (
	sureTag    = 98 // the name has the number of TMDB
	sureName   = 95
	sureOrder  = 99 // MediaManager requested exactly this
	noYear     = 75
	sureOwn    = 80 // somebody has named a title like this before
	lowLength  = 80
	lowUnread  = 60
	lowPart    = 65
	lowEpisode = 60
	lowShort   = 30
	sureRest   = 97
	lowRest    = 70
)

// study finds out what the files of an entry are and where they belong. With examine set
// the entry is complete and its videos are opened.
func (s *Service) study(ctx context.Context, folder domain.Folder, item *store.IntakeItem, files []Listed, arrival acquisition.Arrival, settings Settings, examine bool) (Proposal, error) {
	old := proposalOf(item)
	p := Proposal{AI: old.AI, Parser: naming.Version}
	disc, archive := false, false
	var ask []string
	for _, l := range files {
		f := File{Listed: l, Action: ActionKeep, Confidence: 100}
		rel := inFolder(item, f)
		name := path.Base(rel)
		for dir := range strings.SplitSeq(strings.ToUpper(path.Dir(rel)), "/") {
			disc = disc || dir == "BDMV" || dir == "VIDEO_TS"
		}
		f.Rule = naming.Remainder(rel, l.Size)
		switch {
		case f.Rule != "":
			f.Kind = KindRest
		case naming.Archive(name):
			f.Kind, archive = KindArchive, true
		case naming.Video(name):
			f.Name = naming.Parse(domain.RoleDownload, rel)
			f.Kind = KindExtra
			if f.Name.Kind.Main() {
				f.Kind = KindVideo
				ask = append(ask, rel)
			}
		case naming.Sidecar(name):
			f.Kind = KindSidecar
		default:
			f.Kind = KindOther
		}
		p.Files = append(p.Files, f)
	}
	for i := range p.Files {
		// A note of the same name as a video describes it.
		if f := &p.Files[i]; f.Kind == KindRest && naming.Sidecar(base(item, *f)) && owner(item, *f, p.videos()) != nil {
			f.Kind, f.Rule = KindSidecar, ""
		}
	}
	choice := choiceOf(item)
	if media.Own(choice.TMDBID) && len(ask) == 0 {
		// Somebody has said that it is a title, whatever the name sounds like.
		for i := range p.Files {
			if f := &p.Files[i]; f.Kind == KindExtra {
				f.Kind = KindVideo
				ask = append(ask, inFolder(item, *f))
			}
		}
	}
	found, err := s.files.Recognize(ctx, folder, ask)
	if err != nil {
		return p, err
	}
	for _, f := range p.videos() {
		r := found[inFolder(item, *f)]
		p.Lookup = p.Lookup || !r.Asked
		if err := s.identify(ctx, item, f, r, arrival, choice, p.AI); err != nil {
			return p, err
		}
		if examine {
			s.examine(ctx, item, f, old)
		}
		s.weigh(f, examine)
	}
	if p.Lookup && s.cfg.Get().TMDB.APIKey == "" {
		p.Lookup = false // nobody can be asked, so a person has to know
	}
	if len(ask) == 0 || disc || choice.TMDBID != 0 {
		p.Lookup = false
	}
	// Whatever everybody may see about an entry comes from what everybody may see. That
	// there is something in a hidden folder only shows when an administrator looks.
	hidden, err := s.sight(ctx)
	if err != nil {
		return p, err
	}
	concealed := hidden.secret(item)
	view := domain.AnyoneActor()
	if item.AdminOnly || concealed {
		view = domain.SystemActor()
	}
	if err := s.arrange(ctx, view, item, &p, choice); err != nil {
		return p, err
	}
	s.companions(ctx, item, &p, settings, examine)
	p.Reason = reasonOf(p, settings, arrival, disc, archive)
	p.Concealed = p.Concealed || concealed
	if p.Reason == "" && publishes(p, hidden, concealed) {
		p.Reason = WhyHidden
	}
	return p, nil
}

// publishes reports whether something only administrators know about would become visible
// to everybody. Nobody but them decides about that.
func publishes(p Proposal, hidden sight, concealed bool) bool {
	return concealed && slices.ContainsFunc(p.Files, func(f File) bool { return f.Target != "" && !hidden.folders.Inside(f.Target) })
}

// said returns what a person has decided about a file on its own page while it is still in the
// download folder, or nil.
func (s *Service) said(ctx context.Context, item *store.IntakeItem, f File) (*domain.File, error) {
	v, err := s.store.FileAt(ctx, source(item, f))
	if err != nil || v == nil || v.Size != f.Size || v.ModTime.UnixNano() != f.ModTime {
		return nil, err
	}
	if v.Match == domain.FileIgnored || (v.Match == domain.FileManual && v.TMDBID != 0) {
		return v, nil
	}
	return nil, nil
}

// outdated reports whether somebody has decided something else about a file or its title since
// an entry was looked at.
func (s *Service) outdated(ctx context.Context, item *store.IntakeItem, p Proposal) (bool, error) {
	for _, f := range p.videos() {
		if !f.Own() {
			continue
		}
		if t, err := s.titles.Lookup(ctx, f.TitleKind, f.TMDBID); err != nil || t == nil || t.TMDBID != f.TMDBID {
			return err == nil, err // it was connected with a title of TMDB since
		}
	}
	if choiceOf(item).TMDBID != 0 {
		return false, nil
	}
	for _, f := range p.videos() {
		v, err := s.said(ctx, item, *f)
		if err != nil {
			return false, err
		}
		if v != nil && (v.Match == domain.FileIgnored) != !f.Known() || v != nil && v.Match == domain.FileManual &&
			(v.TitleKind != f.TitleKind || v.TMDBID != f.TMDBID || v.Season != f.Season || !slices.Equal(v.Episodes, f.Episodes)) {
			return true, nil
		}
	}
	return false, nil
}

// identify settles the title of a video.
func (s *Service) identify(ctx context.Context, item *store.IntakeItem, f *File, r inventory.Recognition, arrival acquisition.Arrival, choice Choice, answer *Answer) error {
	f.Season, f.Episodes = max(0, f.Name.Season), f.Name.Episodes
	f.Reason, f.Confidence = r.Doubt, 0
	use := func(t *media.Title) {
		f.TitleKind, f.TMDBID, f.Title, f.Original, f.Year, f.Poster, f.Runtime = t.Kind, t.TMDBID, t.Name, t.OriginalName, t.Year, t.Poster, t.Runtime
		if t.Kind == media.MediaMovie {
			f.Season, f.Episodes = 0, nil
		}
	}
	if choice.TMDBID != 0 {
		t, err := s.titles.Lookup(ctx, choice.Kind, choice.TMDBID)
		if err != nil {
			return err
		}
		if t == nil {
			t = &media.Title{Kind: choice.Kind, TMDBID: choice.TMDBID, Name: choice.Title, Year: choice.Year}
		}
		use(t)
		f.ByPerson, f.Reason, f.Confidence = true, "", 100
		if n, ok := choice.Files[f.Path]; ok && n.Number {
			f.Season, f.Episodes = n.Season, n.Episodes
		} else if t.Kind == media.MediaSeries && (f.Name.Season < 0 || len(f.Name.Episodes) == 0) {
			f.Reason, f.Confidence = domain.DoubtEpisode, 0
		}
		if media.Own(choice.TMDBID) && !f.Own() {
			// The title was connected with one of TMDB since. Nobody has said so about this file.
			f.Connected, f.ByPerson, f.Unsure, f.Reason, f.Confidence = true, false, true, domain.DoubtConnected, 0
		}
		return nil
	}
	if v, err := s.said(ctx, item, *f); err != nil {
		return err
	} else if v != nil {
		f.ByPerson, f.Reason, f.Confidence = true, "", 100
		if v.Match == domain.FileIgnored {
			f.Reason, f.Confidence = domain.DoubtTitle, 0
			return nil
		}
		t, err := s.titles.Lookup(ctx, v.TitleKind, v.TMDBID)
		if err != nil {
			return err
		}
		if t == nil {
			t = &media.Title{Kind: v.TitleKind, TMDBID: v.TMDBID, Name: v.TitleName, Year: v.TitleYear}
		}
		use(t)
		f.Season, f.Episodes = v.Season, v.Episodes
		if v.Unsure && !f.Own() {
			// It was connected since, or somebody has not confirmed it for another reason.
			f.Connected, f.ByPerson, f.Unsure, f.Reason, f.Confidence = true, false, true, domain.DoubtConnected, 0
		}
		return nil
	}
	if arrival.Download == nil {
		own, err := s.files.Recall(ctx, f.Name, item.AdminOnly)
		if err != nil {
			return err
		}
		if own != nil {
			use(own)
			f.Confidence, f.Reason = sureOwn, WhyOwn
			if own.Kind == media.MediaSeries && (len(f.Episodes) == 0 || f.Name.Season < 0) {
				f.Confidence, f.Reason = 0, domain.DoubtEpisode
			}
			return nil
		}
	}
	t := r.Title
	if d := arrival.Download; d != nil {
		switch {
		case t == nil || t.Key() == d.Title.Key():
			title := d.Title
			if t != nil {
				title = *t
			}
			use(&title)
			if f.Own() {
				// It was looked for by hand, and nothing proves that this is the title.
				f.Confidence, f.Reason = sureOwn, WhyOwn
				if title.Kind == media.MediaSeries && (len(f.Episodes) == 0 || f.Name.Season < 0) {
					f.Confidence, f.Reason = 0, domain.DoubtEpisode
				}
				return nil
			}
			if d.Unsure {
				// It was looked for by a name somebody has given, before anybody knew this title.
				f.Connected, f.Unsure, f.Reason, f.Confidence = true, true, domain.DoubtConnected, 0
				return nil
			}
			f.Confidence = sureOrder
			if f.Reason == domain.DoubtTitle || f.Reason == domain.DoubtUnknown || f.Reason == domain.DoubtAmbiguous || f.Reason == domain.DoubtYear {
				f.Reason = ""
			}
			if (f.TitleKind == media.MediaSeries) != (f.Name.Kind == domain.FileEpisode) {
				f.Reason, f.Confidence = domain.DoubtEpisode, 0
			}
		default:
			use(t)
			f.Reason, f.Confidence = WhyOther, 40
			return nil
		}
	} else if t != nil {
		use(t)
		f.Confidence, f.Unsure = sureName, r.Unsure
		switch {
		case f.Name.TMDBID == t.TMDBID && t.TMDBID > 0:
			f.Confidence = sureTag
		case t.Kind == media.MediaMovie && f.Name.Year == 0:
			f.Confidence, f.Reason = noYear, WhyYear
		}
	} else if answer != nil && answer.TMDBID > 0 {
		answer.apply(f, use)
		f.Guessed = true
	}
	if f.Known() && f.TitleKind == media.MediaSeries && f.Confidence > 0 {
		if len(f.Episodes) == 0 || f.Name.Season < 0 {
			f.Reason, f.Confidence = domain.DoubtEpisode, 0
			return nil
		}
		known, err := s.titles.Lookup(ctx, f.TitleKind, f.TMDBID)
		if err != nil {
			return err
		}
		if known == nil || !exists(*known, f.Season, f.Episodes) {
			f.Reason, f.Confidence = WhyEpisode, min(f.Confidence, lowEpisode)
		}
	}
	if doubt := f.Name.Doubt; doubt != "" && doubt != domain.DoubtTitle {
		f.Reason, f.Confidence = doubt, 0
	}
	return nil
}

// exists reports whether TMDB knows these episodes.
func exists(t media.Title, season int, episodes []int) bool {
	for _, sn := range t.Seasons {
		if sn.Number == season {
			return sn.EpisodeCount == 0 || slices.Max(episodes) <= sn.EpisodeCount
		}
	}
	return false
}

// examine reads the technical data of a video, once for each state of the file.
func (s *Service) examine(ctx context.Context, item *store.IntakeItem, f *File, old Proposal) {
	for _, o := range old.Files {
		if o.Listed == f.Listed && o.Probe != domain.ProbeNone {
			f.Tech, f.Probe = o.Tech, o.Probe
			return
		}
	}
	f.Tech, f.Probe = s.files.Examine(ctx, source(item, *f))
}

// weigh lowers the confidence for everything that speaks against it. What a person said
// stays, but is remarked on.
func (s *Service) weigh(f *File, examined bool) {
	lower := func(to int, why string) {
		if f.ByPerson {
			if f.Reason == "" {
				f.Reason = why
			}
			return
		}
		if to < f.Confidence {
			f.Confidence, f.Reason = to, why
		}
	}
	if series := f.Own() && f.TitleKind == media.MediaSeries; !series && (f.Name.Part > 0 || (f.Name.Kind == domain.FileMovie && f.Name.MaybePart > 0 && !naming.Same(f.Title, f.Name.Title))) {
		lower(lowPart, WhyPart)
	}
	if f.Known() && naming.OtherYear(f.Name, f.TitleKind, f.Year, f.Title, f.Original) {
		lower(0, domain.DoubtYear)
	}
	if !examined {
		return
	}
	if f.Probe != domain.ProbeOK || f.Tech.Duration <= 0 {
		lower(lowUnread, WhyUnread)
		return
	}
	if f.Runtime > 0 && f.Known() {
		ratio := f.Tech.Duration / float64(f.Runtime*60)
		if f.TitleKind == media.MediaSeries {
			ratio /= float64(max(1, len(f.Episodes)))
		}
		switch {
		case ratio < 0.5:
			lower(lowShort, WhyShort)
		case ratio < 0.8 || ratio > 1.6:
			lower(lowLength, WhyLength)
		}
	}
}

// companions decides about everything that came with the videos.
func (s *Service) companions(ctx context.Context, item *store.IntakeItem, p *Proposal, settings Settings, examined bool) {
	videos := p.videos()
	smallest, sure := int64(0), len(videos) > 0
	for _, v := range videos {
		if smallest == 0 || v.Size < smallest {
			smallest = v.Size
		}
		sure = sure && v.Confidence >= settings.Threshold && v.Target != ""
	}
	taken := map[string]bool{}
	for _, v := range videos {
		taken[strings.ToLower(v.Target)] = true
	}
	for i := range p.Files {
		f := &p.Files[i]
		switch f.Kind {
		case KindSidecar:
			v := owner(item, *f, videos)
			if v == nil || v.Target == "" {
				f.Confidence = 0
				continue
			}
			target := path.Dir(v.Target) + "/" + base(item, *f)
			if taken[strings.ToLower(target)] {
				f.Confidence = 0
				continue
			}
			taken[strings.ToLower(target)] = true
			f.Of, f.Action, f.Target, f.Confidence, f.Reason = v.Path, ActionMove, target, v.Confidence, ""
		case KindRest:
			f.Confidence = lowRest
			if !sure {
				continue
			}
			certain := f.Rule != naming.RestSample
			if f.Rule == naming.RestSample && f.Size <= smallest/10 && examined {
				// The name says that it is a sample, and so do its size and its length.
				tech, state := s.files.Examine(ctx, source(item, *f))
				certain = state == domain.ProbeOK && tech.Duration > 0 && tech.Duration < naming.LongestSample
				for _, v := range videos {
					certain = certain && v.Tech.Duration > 5*tech.Duration
				}
				f.Tech, f.Probe = tech, state
			}
			// Only next to a video, in a directory that belongs to it and to nothing else.
			certain = certain && slices.ContainsFunc(videos, func(v *File) bool {
				at := source(item, *v)
				return naming.Beside(source(item, *f), at) && naming.Named(at, v.Title)
			})
			if !certain {
				continue // whatever the threshold is
			}
			f.Confidence = sureRest
			if settings.AutoDelete && f.Confidence >= settings.Threshold {
				f.Action = ActionDelete
			}
		}
	}
}

// owner returns the video a sidecar belongs to: the one with the longest name it starts
// with, or the only one there is.
func owner(item *store.IntakeItem, f File, videos []*File) *File {
	var best *File
	for _, v := range videos {
		if naming.Belongs(base(item, f), base(item, *v)) && (best == nil || len(base(item, *v)) > len(base(item, *best))) {
			best = v
		}
	}
	if best == nil && len(videos) == 1 && naming.Subtitle(base(item, f)) {
		return videos[0]
	}
	return best
}

// reasonOf returns why a person has to decide, or an empty string.
func reasonOf(p Proposal, settings Settings, arrival acquisition.Arrival, disc, archive bool) string {
	videos := p.videos()
	switch {
	case arrival.State == acquisition.ArrivalFailed:
		return WhyFailed
	case disc:
		return WhyDisc
	case len(videos) == 0 && archive, archive:
		return WhyArchive
	case len(videos) == 0:
		return WhyNoVideo
	}
	for _, f := range videos {
		if !f.Known() {
			if f.Reason != "" {
				return f.Reason
			}
			return domain.DoubtUnknown
		}
	}
	for _, f := range videos {
		if f.TMDBID != videos[0].TMDBID || f.TitleKind != videos[0].TitleKind {
			return WhySeveral
		}
	}
	for _, f := range videos {
		switch {
		case f.Reason == WhyTwice:
			return WhyTwice
		case f.Clash:
			return WhyClash
		case f.Target == "":
			if f.Reason != "" {
				return f.Reason
			}
			return WhyFolder
		case f.Confidence < settings.Threshold:
			if f.Reason != "" {
				return f.Reason
			}
			return WhyUnsure
		}
	}
	if videos[0].Own() {
		return WhyOwn // never without a person
	}
	return ""
}
