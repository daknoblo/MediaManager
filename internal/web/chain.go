package web

import (
	"context"
	"slices"
	"strconv"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/quality"
)

// ProgressData is the model of the page about everything on its way.
type ProgressData struct {
	Layout   Layout
	Board    chain.Board
	Feedback Feedback
}

// TitleProgressData is what is going on with one title.
type TitleProgressData struct {
	T      *i18n.Translator
	Kind   string
	ID     int64
	Chains []chain.Chain
	Search bool // the viewer can look for releases
}

// Moving reports whether something can change by itself.
func (d TitleProgressData) Moving() bool {
	return slices.ContainsFunc(d.Chains, func(c chain.Chain) bool {
		return c.Mood != chain.Done && c.Mood != chain.Idle && (c.Step != chain.StepWanted || c.State == chain.Approved)
	})
}

func (d TitleProgressData) partial() string {
	return "/partials" + media.TitlePath(d.Kind, d.ID)
}

type chainsKey struct{}

// WithChains attaches what is going on, so that lists of gaps and files can show it.
func WithChains(ctx context.Context, list []chain.Chain) context.Context {
	return context.WithValue(ctx, chainsKey{}, list)
}

// underWay returns what somebody has begun about a part of a title, or nil.
func underWay(ctx context.Context, kind string, id int64, scope domain.Scope) *chain.Chain {
	list, _ := ctx.Value(chainsKey{}).([]chain.Chain)
	c := chain.For(list, kind, id, scope)
	if c == nil || c.Step == chain.StepWanted || c.Step == chain.StepThere {
		return nil
	}
	return c
}

func chainState(t *i18n.Translator, c chain.Chain) string {
	if !c.Plain {
		return t.T("chain.state." + c.State)
	}
	return t.T("chain.plain." + c.State)
}

func chainName(t *i18n.Translator, c chain.Chain) string {
	if c.Name != "" {
		return c.Name
	}
	return titleText(c.Title)
}

func chainScope(t *i18n.Translator, c chain.Chain) string {
	if c.Title.Kind == media.MediaSeries && len(c.Episodes) > 1 {
		return episodesText(c.Scope.Season, c.Episodes)
	}
	return scopeText(t, c.Title.Kind, c.Scope)
}

// chainWhy explains why it does not go on.
func chainWhy(t *i18n.Translator, w chain.Why) string {
	switch w.Area {
	case chain.AreaSearch:
		return t.T("rel.problem." + w.Code)
	case chain.AreaDownload:
		return t.T("dl.problem." + w.Code)
	case chain.AreaService:
		return t.T("chain.service", t.T("svc.problem."+w.Code))
	case chain.AreaWait:
		return t.T("intake.wait." + w.Code)
	case chain.AreaReview:
		return t.T("intake.why." + w.Code)
	case chain.AreaPlan:
		return t.T("plan.waits." + w.Code)
	case chain.AreaStop:
		return t.T("plan.stop." + w.Code)
	case chain.AreaDrive:
		return t.T("chain.drive", t.T("folder.problem."+w.Code))
	case chain.AreaPlace:
		return t.T("chain.place." + w.Code)
	case chain.AreaPreview:
		return t.T("chain.preview." + w.Code)
	default:
		return ""
	}
}

// chainNext says what comes next.
func chainNext(t *i18n.Translator, c chain.Chain) string {
	switch {
	case c.State == chain.There && c.Other:
		return t.T("chain.next.other")
	case c.State == chain.There || c.State == chain.Unwatched || c.Plain:
		return ""
	case c.State == chain.Ready && c.Mood == chain.Busy:
		return t.T("chain.next.readyAuto")
	case c.State == chain.NotFound && c.Wished:
		return t.T("chain.next.notFoundWish")
	default:
		return t.T("chain.next." + c.State)
	}
}

func chainColor(c chain.Chain) string {
	switch c.Mood {
	case chain.Asks:
		return "bg-amber-500/20 text-amber-200"
	case chain.Busy:
		return "bg-sky-500/20 text-sky-200"
	case chain.Shown:
		return "bg-violet-500/20 text-violet-200"
	case chain.Done:
		return "bg-emerald-500/20 text-emerald-200"
	}
	switch c.State {
	case chain.Failed, chain.Lost:
		return "bg-rose-500/20 text-rose-200"
	}
	return ""
}

// chainStep names a step for a title: it is missing, or somebody has asked for it.
func chainStep(t *i18n.Translator, c chain.Chain, s chain.Step) string {
	if s == chain.StepWanted && c.Wished {
		return t.T("chain.step.wished")
	}
	return t.T("chain.step." + string(s))
}

// chainStepOf names the current step for small screens, where the names of all do not fit.
func chainStepOf(t *i18n.Translator, c chain.Chain) string {
	return t.T("chain.stepOf", slices.Index(chain.Steps, c.Step)+1, len(chain.Steps), chainStep(t, c, c.Step))
}

func stepState(c chain.Chain, s chain.Step) string {
	switch {
	case c.Skipped(s):
		return "skipped"
	case c.Reached(s):
		return "reached"
	case c.Step == s:
		return "current"
	default:
		return "ahead"
	}
}

func stepBar(c chain.Chain, s chain.Step) string {
	switch stepState(c, s) {
	case "reached":
		return "bg-emerald-400"
	case "current":
		switch c.Mood {
		case chain.Asks:
			return "bg-amber-400"
		case chain.Shown:
			return "bg-violet-400"
		case chain.Idle, chain.Waits:
			return "bg-slate-400"
		default:
			return "bg-sky-400"
		}
	default:
		return "bg-slate-700"
	}
}

func chainPath(c chain.Chain) string {
	if c.Title.TMDBID <= 0 && c.Name != "" {
		return "/intake/" + strconv.FormatInt(c.Item, 10)
	}
	return media.TitlePath(c.Title.Kind, c.Title.TMDBID)
}

// chainLink is where somebody can do what comes next, and what the link is called. Searching
// and handing over need a form and have no link.
func chainLink(t *i18n.Translator, c chain.Chain) (href, label string) {
	id := func(n int64) string { return strconv.FormatInt(n, 10) }
	switch c.Do {
	case chain.DoChoose:
		if c.State == chain.Failed {
			return releasePath(c.Search), t.T("chain.do.chooseOther")
		}
		if c.Search == 0 {
			return foundPath(c), t.T("chain.do.choose")
		}
		return releasePath(c.Search), t.T("chain.do.choose")
	case chain.DoWatch:
		return releasePath(c.Search), t.T("chain.do.watch")
	case chain.DoApprove:
		return "/wishes", t.T("chain.do.approve")
	case chain.DoDownloads:
		return "/downloads", t.T("chain.do.downloads")
	case chain.DoSort:
		if c.State == chain.Decide {
			return "/intake/" + id(c.Item), t.T("chain.do.decide")
		}
		return "/intake/" + id(c.Item), t.T("chain.do.sort")
	case chain.DoLook:
		return "/intake/" + id(c.Item), t.T("chain.do.look")
	case chain.DoPlan:
		if c.Plan == "" {
			return "/intake/" + id(c.Item), t.T("chain.do.look")
		}
		return "/plans/" + c.Plan, t.T("chain.do.plan")
	case chain.DoCompare:
		return "/intake/compare", t.T("chain.do.compare")
	case chain.DoFolders:
		return "/folders", t.T("chain.do.folders")
	case chain.DoConnect:
		return "/settings/downloads", t.T("chain.do.connections")
	case chain.DoSafety:
		return "/settings/safety", t.T("chain.do.safety")
	default:
		return "", ""
	}
}

// chainSearchLabel says whether somebody has looked for it before.
func chainSearchLabel(t *i18n.Translator, c chain.Chain) string {
	if c.Search > 0 || c.Download > 0 {
		return t.T("chain.do.searchAgain")
	}
	return t.T("chain.do.search")
}

// verdictKnown reports whether a comparison says something worth a badge.
func verdictKnown(v string) bool { return v != "" && v != quality.VerdictUnknown }

func eventColor(kind string) string {
	switch kind {
	case chain.EventMoved, chain.EventLoaded:
		return "bg-emerald-500/20 text-emerald-200"
	case chain.EventFailed, chain.EventStopped, chain.EventDeleted:
		return "bg-rose-500/20 text-rose-200"
	default:
		return ""
	}
}

func eventWho(t *i18n.Translator, e chain.Event) string {
	switch {
	case e.System:
		return t.T("chain.event.system")
	case e.Program && e.Who != "":
		return t.T("chain.event.program", e.Who)
	default:
		return e.Who
	}
}
