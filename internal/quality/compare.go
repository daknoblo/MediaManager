package quality

import (
	"slices"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// Comparison says how a new file compares with what is there.
type Comparison struct {
	Verdict string // of the new file, see below
	Blocked string // why they cannot be compared
	New     []Note // about the new file: what speaks against it and what only it has
	Old     []Note // about what is there
}

// Verdicts about a new file.
const (
	VerdictBetter  = "better"
	VerdictWorse   = "worse"
	VerdictEqual   = "equal"
	VerdictUnknown = "unknown"
	VerdictMixed   = "mixed" // better than some of several files and worse than others
)

// Compare judges a new file against one that is there.
func (p Profile) Compare(fresh, old *domain.File) Comparison {
	g := p.Suggest([]*domain.File{fresh, old})
	out := Comparison{Verdict: VerdictUnknown, Blocked: g.Blocked}
	for _, v := range g.Files {
		notes := append(append([]Note{}, v.Notes...), v.Extra...)
		if v.File == fresh {
			out.New = notes
		} else {
			out.Old = notes
		}
	}
	// Of two that are as good, the smaller one is the better one, so the size is a reason.
	switch d := fresh.Size - old.Size; {
	case fresh.Size <= 0 || old.Size <= 0 || sizeNear(fresh.Size, old.Size):
	case d < 0:
		out.New = append(out.New, Note{Smaller, []any{-d}})
	default:
		out.New = append(out.New, Note{Larger, []any{d}})
	}
	switch {
	case g.Blocked != "" && g.Blocked != BlockedProfile:
	case len(Gains(fresh, []*domain.File{old})) == 0 && len(Gains(old, []*domain.File{fresh})) == 0 && sizeNear(fresh.Size, old.Size):
		out.Verdict = VerdictEqual
	case g.Keep == fresh:
		out.Verdict = VerdictBetter
	case g.Keep == old:
		out.Verdict = VerdictWorse
	}
	return out
}

func sizeNear(a, b int64) bool {
	small, large := min(a, b), max(a, b)
	return large-small <= large/50
}

// Promise is what the name of something that was not loaded yet says about it.
type Promise struct {
	Size  int64
	Parts int // files it consists of, 0 if nobody knows
	Tech  domain.Technical
	// Several is set if it has languages the name does not tell.
	Several bool
}

// Codes of notes about the size.
const (
	Smaller = "smaller" // args: bytes
	Larger  = "larger"  // args: bytes
)

// silent are notes about what names hardly ever tell. Nothing follows from that.
var silent = []string{MoreChannels, MoreSubtitles, MoreBitrate}

// Foresee compares a promise with what is there, by the same rules as files. It is as good
// as the name is. Without anything to compare with the verdict is empty.
func (p Profile) Foresee(offer Promise, have []*domain.File) Comparison {
	var out Comparison
	var verdicts []string
	add := func(to *[]Note, notes []Note) {
		for _, n := range notes {
			if slices.Contains(silent, n.Code) || (len(have) > 1 && (n.Code == Smaller || n.Code == Larger)) || slices.ContainsFunc(*to, func(o Note) bool { return o.Code == n.Code && slices.Equal(o.Args, n.Args) }) {
				continue
			}
			*to = append(*to, n)
		}
	}
	for _, h := range have {
		fresh := &domain.File{Size: offer.Size / int64(max(1, offer.Parts)), Confirmed: true, Probe: domain.ProbeOK, Name: h.Name, Tech: offer.Tech}
		if offer.Parts == 0 {
			fresh.Size = offer.Size / int64(len(have))
		}
		// Whatever the name does not say counts as the same.
		fresh.Tech.Duration, fresh.Tech.BitDepth, fresh.Tech.VideoBitrate = h.Tech.Duration, h.Tech.BitDepth, 0
		fresh.Tech.Audio = nil
		for _, a := range offer.Tech.Audio {
			fresh.Tech.Audio = append(fresh.Tech.Audio, domain.Track{Language: a.Language, Channels: channels(h.Tech)})
		}
		if offer.Several || len(offer.Tech.Audio) == 0 {
			fresh.Tech.Audio = append(fresh.Tech.Audio, h.Tech.Audio...)
		}
		c := p.Compare(fresh, h)
		if offer.Tech.Height == 0 && c.Blocked == "" {
			c.Verdict = VerdictUnknown
		}
		verdicts = append(verdicts, c.Verdict)
		out.Blocked = c.Blocked
		add(&out.New, c.New)
		add(&out.Old, c.Old)
	}
	out.Verdict = Together(verdicts...)
	return out
}

// Improves returns those of the gains the profile asks for: more lines up to what is wanted,
// a high dynamic range if it matters, and the wanted languages.
func (p Profile) Improves(gains []Note, have []*domain.File) []Note {
	least := 0
	for i, f := range have {
		if n := f.Tech.Lines(); i == 0 || n < least {
			least = n
		}
	}
	var out []Note
	for _, n := range gains {
		switch n.Code {
		case MoreHeight:
			if p.Height > 0 && float64(least) >= float64(p.Height)*tolerance {
				continue
			}
		case MoreRange:
			if !p.KeepRange {
				continue
			}
		case MoreLanguage:
			if !p.KeepLanguages && !slices.Contains(n.Args, any(p.Language)) {
				continue
			}
		default:
			continue
		}
		out = append(out, n)
	}
	return out
}

// Together sums up what was said about one new file and several others.
func Together(verdicts ...string) string {
	has := func(v string) bool { return slices.Contains(verdicts, v) }
	switch {
	case len(verdicts) == 0:
		return ""
	case has(VerdictUnknown):
		return VerdictUnknown
	case has(VerdictMixed), has(VerdictBetter) && has(VerdictWorse):
		return VerdictMixed
	case has(VerdictWorse):
		return VerdictWorse
	case has(VerdictBetter):
		return VerdictBetter
	default:
		return VerdictEqual
	}
}
