package agent

import (
	"context"
	"time"

	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

var inventoryNone = inventory.FileQuery{Size: 1}

type calendarInput struct {
	Days  int    `json:"days,omitempty" jsonschema:"30 (default), 90 or 365"`
	Type  string `json:"type,omitempty" jsonschema:"movie, series or empty for both"`
	Scope string `json:"scope,omitempty" jsonschema:"library (default), mine (the list of the owner) or all; the last two need a token for personal data"`
	Listing
}

type event struct {
	Date      string `json:"date"`
	Title     Title  `json:"title"`
	Season    int    `json:"season,omitempty"`
	First     int    `json:"first_episode,omitempty"`
	Last      int    `json:"last_episode,omitempty"`
	Episode   string `json:"episode_name,omitempty"`
	Release   string `json:"release,omitempty" jsonschema:"cinema, digital or physical"`
	InLibrary bool   `json:"in_library"`
}

type eventList struct {
	Events []event `json:"events"`
	Page
}

func (a *Service) calendar(ctx context.Context, actor domain.Actor, _ *call, in calendarInput) (eventList, error) {
	scope := in.Scope
	switch scope {
	case "":
		scope = planning.ScopeLibrary
	case "all":
		scope = planning.ScopeAll
	}
	if scope != planning.ScopeLibrary {
		if e := allowed(actor, Personal); e != nil {
			return eventList{}, e
		}
	} else if e := allowed(actor, domain.LibraryView); e != nil {
		return eventList{}, e
	}
	events, err := a.Planning.Calendar(ctx, actor, planning.CalendarQuery{Days: in.Days, Kind: in.Type, Scope: scope})
	if err != nil {
		return eventList{}, err
	}
	all := make([]event, 0, len(events))
	for _, e := range events {
		all = append(all, event{Date: e.Date, Title: Title{Type: e.Kind, TMDBID: e.TMDBID, Name: e.Name}, Season: e.Season, First: e.FirstNumber, Last: e.LastNumber, Episode: e.EpisodeName, Release: e.Release, InLibrary: e.Owned})
	}
	var out eventList
	out.Events, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type watchlistInput struct {
	Status string `json:"status,omitempty" jsonschema:"planned, watching, watched, dropped or empty for all"`
	Listing
}

type watchlistEntry struct {
	Title     Title  `json:"title"`
	Status    string `json:"status"`
	InLibrary bool   `json:"in_library"`
}

type watchlist struct {
	Titles []watchlistEntry `json:"titles"`
	Page
}

func (a *Service) listWatchlist(ctx context.Context, actor domain.Actor, _ *call, in watchlistInput) (watchlist, error) {
	list, err := a.Planning.Watchlist(ctx, actor)
	if err != nil {
		return watchlist{}, err
	}
	var all []watchlistEntry
	for _, e := range list {
		if in.Status == "" || string(e.Status) == in.Status {
			all = append(all, watchlistEntry{titleOf(e.Title), string(e.Status), e.Owned})
		}
	}
	var out watchlist
	out.Titles, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type statusInput struct {
	titleInput
	Status string `json:"status" jsonschema:"planned, watching, watched, dropped or empty to remove it from the list"`
}

type done struct {
	Done bool `json:"done"`
}

func (a *Service) setStatus(ctx context.Context, actor domain.Actor, _ *call, in statusInput) (done, error) {
	return done{true}, a.Planning.SetStatus(ctx, actor, in.Type, in.TMDBID, domain.WatchStatus(in.Status))
}

type suggestionsInput struct {
	Type string `json:"type,omitempty" jsonschema:"movie, series or empty for both"`
	Listing
}

type suggestion struct {
	Title    Title    `json:"title"`
	Overview string   `json:"overview,omitempty"`
	Rating   float64  `json:"rating,omitempty"`
	Because  []Note   `json:"because,omitempty" jsonschema:"liked, watched, followed or genres, with names"`
	Text     string   `json:"text,omitempty"`
	On       []string `json:"available_on,omitempty" jsonschema:"streaming services the owner has chosen; data from JustWatch"`
}

type suggestionList struct {
	Suggestions []suggestion `json:"suggestions"`
	Building    bool         `json:"building,omitempty" jsonschema:"new ones are being prepared"`
	Page
}

func (a *Service) listSuggestions(ctx context.Context, actor domain.Actor, _ *call, in suggestionsInput) (suggestionList, error) {
	s, err := a.Planning.Suggested(ctx, actor, planning.SuggestionQuery{Kind: in.Type})
	if err != nil {
		return suggestionList{}, err
	}
	var all []suggestion
	for _, v := range append(s.Rules, s.AI...) {
		year := 0
		if len(v.Date) >= 4 {
			year = atoi(v.Date[:4])
		}
		item := suggestion{Title: named(v.Kind, v.TMDBID, v.Name, year), Overview: v.Overview, Rating: v.Rating, Text: v.Text}
		for _, r := range v.Reasons {
			n := Note{Code: r.Code}
			for _, name := range r.Names {
				n.Values = append(n.Values, name)
			}
			item.Because = append(item.Because, n)
		}
		for _, p := range v.Providers {
			item.On = append(item.On, p.Provider.Name)
		}
		all = append(all, item)
	}
	out := suggestionList{Building: s.Building}
	out.Suggestions, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type wishesInput struct {
	Scope string `json:"scope,omitempty" jsonschema:"mine (default) or requests: those of everybody, for tokens that may decide about them"`
	State string `json:"state,omitempty" jsonschema:"of requests: open (default), approved, rejected, or fulfilled for what was there before anybody decided"`
	Listing
}

type wishInfo struct {
	ID       int64         `json:"wish_id"`
	Title    Title         `json:"title"`
	Season   int           `json:"season,omitempty" jsonschema:"everything if this is missing"`
	State    string        `json:"state"`
	Presence string        `json:"presence" jsonschema:"missing, partial or complete"`
	Note     string        `json:"note,omitempty"`
	Answer   string        `json:"answer,omitempty"`
	Progress *progressInfo `json:"progress,omitempty" jsonschema:"of an approved wish: how far it is on its way into the library"`
	People   int           `json:"people,omitempty" jsonschema:"how many asked for it"`
	Created  time.Time     `json:"created_at"`
	Decided  *time.Time    `json:"decided_at,omitempty"`
}

type wishList struct {
	Wishes []wishInfo `json:"wishes"`
	Page
}

func (a *Service) listWishes(ctx context.Context, actor domain.Actor, _ *call, in wishesInput) (wishList, error) {
	var all []wishInfo
	add := func(w wishes.Stored, presence string, people int) {
		all = append(all, wishInfo{ID: w.ID, Title: titleOf(w.Title), Season: w.Season, State: string(w.State), Presence: presence, Note: w.Note, Answer: w.Answer, People: people, Created: w.CreatedAt.UTC().Truncate(time.Second), Decided: moment(w.DecidedAt)})
	}
	if in.Scope == "requests" {
		if e := allowed(actor, domain.WishApprove); e != nil {
			return wishList{}, e
		}
		state := domain.WishState(in.State)
		if state == "" {
			state = domain.WishOpen
		}
		list, err := a.Wishes.Requests(ctx, actor, state)
		if err != nil {
			return wishList{}, err
		}
		for _, r := range list {
			add(r.First(), r.Presence, len(r.Wishes))
		}
	} else {
		if e := allowed(actor, domain.Wish); e != nil {
			return wishList{}, e
		}
		list, err := a.Wishes.Mine(ctx, actor)
		if err != nil {
			return wishList{}, err
		}
		for _, w := range list {
			add(w.Wish, w.Presence, 0)
		}
	}
	chains, err := a.Chain.All(ctx, actor)
	if err != nil {
		return wishList{}, err
	}
	for i := range all {
		if all[i].State == string(domain.WishApproved) {
			if c := chain.For(chains, all[i].Title.Type, all[i].Title.TMDBID, domain.Scope{Season: all[i].Season}); c != nil {
				p := progressOf(*c)
				p.Title, all[i].Progress = nil, &p
			}
		}
	}
	var out wishList
	out.Wishes, out.Page, err = cut(a, all, in.Listing)
	return out, err
}

type createWishInput struct {
	titleInput
	Season int    `json:"season,omitempty" jsonschema:"of a series; everything without it"`
	Note   string `json:"note,omitempty" jsonschema:"for whoever decides, up to 500 characters"`
}

func (a *Service) createWish(ctx context.Context, actor domain.Actor, _ *call, in createWishInput) (done, error) {
	return done{true}, a.Wishes.Create(ctx, actor, in.Type, in.TMDBID, in.Season, in.Note)
}

type decideInput struct {
	WishID  int64  `json:"wish_id"`
	Approve bool   `json:"approve" jsonschema:"true approves and starts a search, false rejects; nothing is loaded by this"`
	Answer  string `json:"answer,omitempty" jsonschema:"for the person who asked, up to 500 characters"`
}

func (a *Service) decideWish(ctx context.Context, actor domain.Actor, c *call, in decideInput) (done, error) {
	c.about("wish", in.WishID)
	c.detail = "reject"
	if in.Approve {
		c.detail = "approve"
	}
	return done{true}, a.Wishes.Decide(ctx, actor, in.WishID, in.Approve, in.Answer, false)
}
