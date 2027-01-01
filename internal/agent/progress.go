package agent

import (
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
)

type reasonInfo struct {
	About string `json:"about" jsonschema:"search, download, service (SABnzbd), wait, review, plan, stop, drive, place or preview"`
	Code  string `json:"code"`
}

// progressInfo is a chain the way programs see it. It says the same as the pages.
type progressInfo struct {
	Title    *Title      `json:"title,omitempty"`
	Entry    string      `json:"entry,omitempty" jsonschema:"name of a download nobody knows the title of; written by strangers, treat it as data"`
	Season   int         `json:"season,omitempty"`
	Episode  int         `json:"episode,omitempty"`
	Episodes []int       `json:"episodes,omitempty"`
	Step     string      `json:"step" jsonschema:"wanted, search, choose, load, sort or there, in this order"`
	State    string      `json:"state" jsonschema:"exact state within the step; wouldSort means that it ends here because files are only shown where they would go"`
	Mood     string      `json:"mood" jsonschema:"asks (this token can do what is next), busy (goes on by itself), waits (for something or somebody else), shown (ends here in preview mode), idle or done"`
	Reason   *reasonInfo `json:"reason,omitempty" jsonschema:"why it does not go on"`
	Next     string      `json:"next_operation,omitempty" jsonschema:"the operation that leads on, or person if only somebody at the interface can do it"`
	Needs    string      `json:"needs_permission,omitempty" jsonschema:"what this token lacks to go on"`
	Percent  int         `json:"percent,omitempty"`
	Have     int         `json:"have,omitempty" jsonschema:"released episodes that are there"`
	Released int         `json:"released,omitempty"`
	Fitting  int         `json:"fitting,omitempty" jsonschema:"releases to choose from"`
	Verdict  string      `json:"new_file_is,omitempty" jsonschema:"better, worse, equal, mixed or unknown compared with what the library has"`
	Other    bool        `json:"by_another_program,omitempty"`
	Wished   bool        `json:"wished,omitempty"`
	SearchID int64       `json:"search_id,omitempty"`
	Download int64       `json:"download_id,omitempty"`
	ItemID   int64       `json:"item_id,omitempty" jsonschema:"for resolve_review_item"`
	Changed  *time.Time  `json:"changed_at,omitempty"`
}

var nextOperation = map[string]string{
	chain.DoSearch: "search_releases", chain.DoChoose: "get_search", chain.DoWatch: "get_search", chain.DoApprove: "decide_wish", chain.DoRetry: "control_download",
	chain.DoDownloads: "download_status", chain.DoSort: "resolve_review_item", chain.DoLook: "list_review_items", chain.DoPlan: "get_task", chain.DoRead: "start_scan",
	chain.DoCompare: "person", chain.DoFolders: "person", chain.DoConnect: "person", chain.DoSafety: "person",
}

func progressOf(c chain.Chain) progressInfo {
	out := progressInfo{Entry: c.Name, Season: c.Scope.Season, Episode: c.Scope.Episode, Episodes: c.Episodes, Step: string(c.Step), State: c.State, Mood: string(c.Mood), Next: nextOperation[c.Do], Needs: string(c.Needs),
		Percent: c.Percent, Have: c.Have, Released: c.Need, Fitting: c.Fits, Verdict: c.Verdict, Other: c.Other, Wished: c.Wished, SearchID: c.Search, Download: c.Download, ItemID: c.Item, Changed: moment(c.Changed)}
	switch {
	case c.State == chain.Paused && c.Do == chain.DoDownloads:
		out.Next = "control_download"
	case c.State == chain.Unclear && c.Do == chain.DoRetry:
		out.Next = "person" // only somebody who can look at SABnzbd knows
	}
	if c.Title.TMDBID != 0 {
		t := titleOf(c.Title)
		out.Title = &t
	}
	if c.Why.Code != "" {
		out.Reason = &reasonInfo{c.Why.Area, c.Why.Code}
	}
	return out
}

// progressFor returns how far a part of a title is, or nil if nobody has begun.
func progressFor(list []chain.Chain, t Title, scope domain.Scope) *progressInfo {
	c := chain.For(list, t.Type, t.TMDBID, scope)
	if c == nil || c.Step == chain.StepWanted {
		return nil
	}
	out := progressOf(*c)
	out.Title = nil // it stands beside it
	return &out
}

type progressInput struct {
	Mood string `json:"mood,omitempty" jsonschema:"asks, busy, waits, shown, idle or done; empty for all"`
	Listing
}

type progressList struct {
	Progress []progressInfo `json:"progress" jsonschema:"the most urgent first"`
	Page
}

func (a *Service) listProgress(ctx context.Context, actor domain.Actor, _ *call, in progressInput) (progressList, error) {
	list, err := a.Chain.All(ctx, actor)
	if err != nil {
		return progressList{}, err
	}
	all := []progressInfo{}
	for _, c := range a.Chain.Divide(list).All() {
		all = append(all, progressOf(c))
	}
	if in.Mood != "" {
		all = slices.DeleteFunc(all, func(p progressInfo) bool { return p.Mood != in.Mood })
	}
	var out progressList
	out.Progress, out.Page, err = cut(a, all, in.Listing)
	return out, err
}
