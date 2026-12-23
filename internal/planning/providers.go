package planning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/connectors/tmdb"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// Endings that mark a variant of a service: plans with ads, price levels and
// channels booked through another service.
var variant = regexp.MustCompile(`(?i)\s+(?:(?:standard|basic|premium|essential)?\s*with ads|standard|basic|premium|essential|(?:amazon|apple tv|roku premium)\s*channel)$`)

// baseName strips variant endings from the name of a provider.
func baseName(name string) string {
	name = strings.TrimSpace(name)
	for {
		shorter := strings.TrimSpace(variant.ReplaceAllString(name, ""))
		if shorter == name || shorter == "" {
			return name
		}
		name = shorter
	}
}

var notWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// groupKey turns a provider name into the key its variants share.
func groupKey(name string) string {
	base := strings.ReplaceAll(strings.ToLower(baseName(name)), "+", " plus")
	return strings.Trim(notWord.ReplaceAllString(base, "-"), "-")
}

func assignGroup(id int64, name string) string {
	if key := groupKey(name); key != "" {
		return key
	}
	return fmt.Sprintf("provider-%d", id)
}

// refreshProviders loads the current services of the configured region.
func (s *Service) refreshProviders(ctx context.Context) error {
	settings := s.cfg.Get()
	region := settings.TMDB.Region
	if settings.TMDB.APIKey == "" || region == "" {
		return nil
	}
	known := map[int64]*domain.Provider{}
	var order []int64
	client := s.client(settings)
	for _, series := range []bool{false, true} {
		list, err := client.Providers(ctx, series, region)
		if err != nil {
			return err
		}
		for _, p := range list {
			if p.ID <= 0 || strings.TrimSpace(p.Name) == "" {
				continue
			}
			entry := known[p.ID]
			if entry == nil {
				entry = &domain.Provider{Region: region, ID: p.ID, Name: strings.TrimSpace(p.Name), Logo: p.LogoPath, Priority: p.Priority, Group: assignGroup(p.ID, p.Name)}
				known[p.ID] = entry
				order = append(order, p.ID)
			}
			entry.Priority = min(entry.Priority, p.Priority)
			entry.Series = entry.Series || series
			entry.Movies = entry.Movies || !series
		}
	}
	if len(order) == 0 {
		return errors.New("TMDB lists no providers for the region")
	}
	providers := make([]domain.Provider, 0, len(order))
	for _, id := range order {
		providers = append(providers, *known[id])
	}
	if err := s.store.ReplaceProviders(ctx, region, providers); err != nil {
		return err
	}
	s.log.Info("streaming providers refreshed", "region", region, "providers", len(providers))
	return nil
}

// ProviderGroup is one service with its variants and the choice of the acting
// person.
type ProviderGroup struct {
	Key     string
	Name    string
	Logo    string
	Active  bool
	Members []domain.Provider
	domain.ProviderChoice
}

func groupProviders(providers []domain.Provider) []ProviderGroup {
	var out []ProviderGroup
	index := map[string]int{}
	for _, p := range providers {
		key := p.GroupKey()
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, ProviderGroup{Key: key, Name: p.Name, Logo: p.Logo})
		}
		g := &out[i]
		g.Members = append(g.Members, p)
		g.Active = g.Active || p.Active
		// The plain service names the group, not one of its variants.
		if baseName(g.Name) != g.Name && baseName(p.Name) == p.Name {
			g.Name, g.Logo = p.Name, p.Logo
		}
	}
	for i := range out {
		if len(out[i].Members) > 1 {
			out[i].Name = baseName(out[i].Name)
		}
	}
	return out
}

// Providers returns the services of the region with the own choice. loading is
// set while the list is requested for the first time.
func (s *Service) Providers(ctx context.Context, actor domain.Actor) (groups []ProviderGroup, loading bool, err error) {
	if !actor.Member() {
		return nil, false, domain.ErrForbidden
	}
	region := s.Region()
	providers, err := s.store.Providers(ctx, region)
	if err != nil {
		return nil, false, err
	}
	if len(providers) == 0 && s.Configured() && region != "" {
		// A new region: do not wait for the weekly refresh.
		if _, err := s.queue.Enqueue(ctx, tasks.Request{Type: TaskProviders, Priority: 2}); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	}
	groups, err = s.groups(ctx, actor.UserID)
	return groups, false, err
}

// groups returns the known services of the region with the choice of one person.
func (s *Service) groups(ctx context.Context, userID int64) ([]ProviderGroup, error) {
	providers, err := s.store.Providers(ctx, s.Region())
	if err != nil {
		return nil, err
	}
	choices, err := s.store.UserProviders(ctx, userID)
	if err != nil {
		return nil, err
	}
	groups := groupProviders(providers)
	for i := range groups {
		groups[i].ProviderChoice = choices[groups[i].Key]
	}
	return groups, nil
}

// SetProviders stores the own choice for the groups that were shown.
func (s *Service) SetProviders(ctx context.Context, actor domain.Actor, choices map[string]domain.ProviderChoice) error {
	if !actor.Member() {
		return domain.ErrForbidden
	}
	providers, err := s.store.Providers(ctx, s.Region())
	if err != nil {
		return err
	}
	valid := map[string]bool{}
	for _, p := range providers {
		valid[p.GroupKey()] = true
	}
	for key := range choices {
		if !valid[key] {
			return ErrInvalid
		}
	}
	return s.store.SetUserProviders(ctx, actor.UserID, choices)
}

// ProviderList returns every provider of the region for corrections.
func (s *Service) ProviderList(ctx context.Context, actor domain.Actor) ([]domain.Provider, error) {
	if !actor.Can(domain.Settings) {
		return nil, domain.ErrForbidden
	}
	return s.store.Providers(ctx, s.Region())
}

// SetProviderGroup joins a provider with another one, or restores the rule.
func (s *Service) SetProviderGroup(ctx context.Context, actor domain.Actor, id int64, group string) error {
	if !actor.Can(domain.Settings) {
		return domain.ErrForbidden
	}
	region := s.Region()
	providers, err := s.store.Providers(ctx, region)
	if err != nil {
		return err
	}
	valid := group == ""
	for _, p := range providers {
		if p.ID == id && p.Group == group {
			group = "" // the rule says the same
		}
		valid = valid || p.Group == group
	}
	if !valid {
		return ErrInvalid
	}
	return s.store.SetProviderGroup(ctx, region, id, group)
}

// offers names the providers of a title. pending is set while their names are
// not known yet.
func (s *Service) offers(ctx context.Context, actor domain.Actor, t *media.Title) (out []Offer, pending bool, err error) {
	if len(t.Offers) == 0 {
		return nil, false, nil
	}
	providers, err := s.store.Providers(ctx, t.Region)
	if err != nil {
		return nil, false, err
	}
	if len(providers) == 0 && s.Configured() {
		_, err := s.queue.Enqueue(ctx, tasks.Request{Type: TaskProviders, Priority: 2})
		return nil, true, err
	}
	byID := map[int64]domain.Provider{}
	for _, p := range providers {
		byID[p.ID] = p
	}
	choices, err := s.store.UserProviders(ctx, actor.UserID)
	if err != nil {
		return nil, false, err
	}
	for _, o := range t.Offers {
		p, ok := byID[o.ProviderID]
		if !ok {
			continue // listed for the title before the weekly refresh knows it
		}
		out = append(out, Offer{Kind: o.Kind, Provider: p, Subscribed: choices[p.GroupKey()].Subscribed, Wanted: choices[p.GroupKey()].Wanted})
	}
	slices.SortStableFunc(out, func(a, b Offer) int { return cmp.Compare(a.Provider.Priority, b.Provider.Priority) })
	return out, false, nil
}

// clientFor returns a client for interactive requests.
func (s *Service) clientFor() *tmdb.Client { return s.client(s.cfg.Get()) }
