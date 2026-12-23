package planning

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// CheckItem is a title of the own history or list that a service has.
type CheckItem struct {
	Title  media.Title
	Status domain.WatchStatus
	Last   string // when it was last watched, empty if never
	// Relevant titles would be missed: they are planned, being watched or
	// continue. The others have been watched already.
	Relevant bool
	Owned    bool
	// Instead names other subscriptions and services without a fee that have it.
	Instead []Offer
	// Elsewhere names services the person does not pay for.
	Elsewhere []Offer
}

// ServiceCheck says what would be missing without one subscription.
type ServiceCheck struct {
	Service ProviderGroup
	Only    []CheckItem // nowhere else among what the person has
	Also    []CheckItem // also on other subscriptions or free of charge
	Owned   []CheckItem // in the library
}

// Relevant counts the titles of a list that would be missed.
func Relevant(items []CheckItem) int {
	n := 0
	for _, i := range items {
		if i.Relevant {
			n++
		}
	}
	return n
}

// Check compares all subscriptions of a person.
type Check struct {
	Services []ServiceCheck
	Titles   int // considered
	Nowhere  int // without any offer in the region
	Unknown  int // whose offers were not loaded yet
	Oldest   time.Time
	Newest   time.Time
	Region   string
	Loading  bool // the services themselves are not known yet
}

// CheckSubscriptions says for every subscription which titles of the own history
// and list only it has. It reflects what is stored; offers are renewed weekly.
func (s *Service) CheckSubscriptions(ctx context.Context, actor domain.Actor) (Check, error) {
	out := Check{Region: s.Region()}
	if !actor.Member() {
		return out, domain.ErrForbidden
	}
	groups, loading, err := s.Providers(ctx, actor)
	if err != nil {
		return out, err
	}
	out.Loading = loading
	for _, g := range groups {
		if g.Subscribed {
			out.Services = append(out.Services, ServiceCheck{Service: g})
		}
	}
	items, err := s.checked(ctx, actor.UserID)
	if err != nil {
		return out, err
	}
	keys := make([]string, 0, len(items))
	for _, i := range items {
		keys = append(keys, i.Title.Key())
	}
	offers, err := s.store.OffersOf(ctx, keys)
	if err != nil {
		return out, err
	}
	out.Titles = len(items)
	for _, item := range items {
		t := item.Title
		if t.FetchedAt.IsZero() || t.Region != out.Region {
			out.Unknown++
			if s.Configured() {
				if _, err := s.queue.Enqueue(ctx, followRequest(t.Kind, t.TMDBID)); err != nil {
					return out, err
				}
			}
			continue
		}
		if out.Oldest.IsZero() || t.FetchedAt.Before(out.Oldest) {
			out.Oldest = t.FetchedAt
		}
		if t.FetchedAt.After(out.Newest) {
			out.Newest = t.FetchedAt
		}
		have := streams(offers[t.Key()], groups)
		if len(have) == 0 {
			out.Nowhere++
			continue
		}
		for i := range out.Services {
			c := &out.Services[i]
			here := slices.IndexFunc(have, func(o Offer) bool { return o.Provider.GroupKey() == c.Service.Key })
			if here < 0 {
				continue
			}
			entry := item
			entry.Instead, entry.Elsewhere = nil, nil
			for n, o := range have {
				switch {
				case n == here:
				case o.Subscribed || o.Kind != media.OfferFlatrate:
					entry.Instead = append(entry.Instead, o)
				default:
					entry.Elsewhere = append(entry.Elsewhere, o)
				}
			}
			switch {
			case entry.Owned:
				c.Owned = append(c.Owned, entry)
			case len(entry.Instead) > 0:
				c.Also = append(c.Also, entry)
			default:
				c.Only = append(c.Only, entry)
			}
		}
	}
	return out, nil
}

// checked returns the titles that matter for a decision, those that would be
// missed first.
func (s *Service) checked(ctx context.Context, userID int64) ([]CheckItem, error) {
	history, err := s.store.History(ctx, userID)
	if err != nil {
		return nil, err
	}
	list, err := s.store.UserTitles(ctx, userID)
	if err != nil {
		return nil, err
	}
	owned, err := s.library.Owned(ctx)
	if err != nil {
		return nil, err
	}
	statuses := map[string]domain.WatchStatus{}
	for _, e := range list {
		statuses[e.Title.Key()] = e.Status
	}
	var out []CheckItem
	known := map[string]bool{}
	add := func(t media.Title, last string) {
		key := t.Key()
		if known[key] || statuses[key] == domain.StatusDropped {
			return
		}
		known[key] = true
		item := CheckItem{Title: t, Status: statuses[key], Last: last, Owned: owned[key]}
		switch item.Status {
		case domain.StatusPlanned, domain.StatusWatching:
			item.Relevant = true
		default:
			// More episodes of a series somebody watched will come.
			item.Relevant = t.Kind == media.MediaSeries && t.NextEpisode != nil
		}
		out = append(out, item)
	}
	for _, h := range history {
		add(h.Title, h.Last)
	}
	for _, e := range list {
		add(e.Title, "")
	}
	slices.SortStableFunc(out, func(a, b CheckItem) int {
		if a.Relevant != b.Relevant {
			if a.Relevant {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Last, a.Last), cmp.Compare(a.Title.Name, b.Title.Name))
	})
	return out, nil
}
