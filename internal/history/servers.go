package history

import (
	"context"
	"errors"
	"strings"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/source"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

// servers returns the usable media servers by ID.
func (s *Service) servers() map[string]config.Source {
	out := map[string]config.Source{}
	for _, src := range s.cfg.Get().Sources {
		if src.Enabled && src.Type != media.Virtual && src.Jellyfin.URL != "" && src.Jellyfin.APIKey != "" {
			out[src.ID] = src
		}
	}
	return out
}

func (s *Service) viewers(src config.Source) (source.Viewers, error) {
	adapter, err := s.server(src)
	if err != nil {
		return nil, err
	}
	v, ok := adapter.(source.Viewers)
	if !ok {
		return nil, errors.New("the media server does not tell what its users watch")
	}
	return v, nil
}

// ServerAccounts lists the accounts of a media server for linking.
type ServerAccounts struct {
	SourceID string
	Name     string
	Accounts []media.Account
	Failed   bool
}

// Accounts returns the accounts of all media servers. Only administrators link
// them: whoever chooses the account chooses whose history appears.
func (s *Service) Accounts(ctx context.Context, actor domain.Actor) ([]ServerAccounts, error) {
	if !actor.Administrator() {
		return nil, domain.ErrForbidden
	}
	var out []ServerAccounts
	for _, src := range s.cfg.Get().Sources {
		if _, usable := s.servers()[src.ID]; !usable {
			continue
		}
		entry := ServerAccounts{SourceID: src.ID, Name: src.Name}
		v, err := s.viewers(src)
		if err == nil {
			entry.Accounts, err = v.Accounts(ctx)
		}
		if err != nil {
			s.log.Warn("accounts of a media server unavailable", "source", src.Name, "err", err)
			entry.Failed = true
		}
		out = append(out, entry)
	}
	return out, nil
}

// Links returns which accounts people are linked with, by user ID.
func (s *Service) Links(ctx context.Context, actor domain.Actor) (map[int64][]store.ServerLink, error) {
	if !actor.Administrator() {
		return nil, domain.ErrForbidden
	}
	links, err := s.store.ServerLinks(ctx, 0)
	if err != nil {
		return nil, err
	}
	out := map[int64][]store.ServerLink{}
	for _, l := range links {
		out[l.UserID] = append(out[l.UserID], l)
	}
	return out, nil
}

// Link connects a person with an account of a media server, or removes the
// connection if account is empty.
func (s *Service) Link(ctx context.Context, actor domain.Actor, userID int64, sourceID, account string) error {
	if !actor.Administrator() {
		return domain.ErrForbidden
	}
	src, ok := s.servers()[sourceID]
	if !ok {
		return ErrInvalid
	}
	link := store.ServerLink{UserID: userID, SourceID: sourceID}
	if account != "" {
		v, err := s.viewers(src)
		if err != nil {
			return errors.Join(ErrServer, err)
		}
		accounts, err := v.Accounts(ctx)
		if err != nil {
			return errors.Join(ErrServer, err)
		}
		for _, a := range accounts {
			if a.ID == account {
				link.External, link.Name = a.ID, a.Name
			}
		}
		if link.External == "" {
			return ErrInvalid
		}
	}
	if err := s.store.SetServerLink(ctx, link); err != nil {
		return err
	}
	if link.External == "" {
		return s.enqueue(ctx, TaskDigest, userID)
	}
	return s.enqueue(ctx, TaskServers, userID)
}

// ForgetServer removes all links with a media server that was removed.
func (s *Service) ForgetServer(ctx context.Context, sourceID string) error {
	return s.store.ForgetServer(ctx, sourceID)
}

// readServers reads what linked people have watched. User 0 means everybody. One
// server that does not answer does not stop the others.
func (s *Service) readServers(ctx context.Context, userID int64) error {
	links, err := s.store.ServerLinks(ctx, userID)
	if err != nil || len(links) == 0 {
		return err
	}
	servers := s.servers()
	known, err := s.items(ctx)
	if err != nil {
		return err
	}
	var failed error
	for _, l := range links {
		src, ok := servers[l.SourceID]
		if !ok {
			continue
		}
		if on, err := s.on(ctx, l.UserID, store.SettingJellyfin); err != nil {
			return err
		} else if !on {
			continue
		}
		v, err := s.viewers(src)
		var watched []media.Watched
		if err == nil {
			watched, err = v.Watched(ctx, l.External)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.log.Warn("watched titles of a media server unavailable", "source", src.Name)
			failed = ErrServer
			continue
		}
		var present []string
		for ref, t := range known {
			if strings.HasPrefix(ref, l.SourceID+"/") {
				present = append(present, t.Key())
			}
		}
		var events []store.ServerWatched
		for _, w := range watched {
			// Only titles of the compared libraries are known.
			if t, ok := known[l.SourceID+"/"+w.ItemID]; ok {
				events = append(events, store.ServerWatched{Title: t, Season: w.Season, Number: w.Number, Date: w.Date})
			}
		}
		changed, err := s.store.ReplaceServerEvents(ctx, l, events, present)
		if err != nil {
			return err
		}
		if changed {
			if err := s.enqueue(ctx, TaskDigest, l.UserID); err != nil {
				return err
			}
		}
	}
	if failed != nil && userID == 0 {
		return tasks.Permanent(failed) // the next regular run tries again
	}
	return failed
}

// items maps what media servers call their titles to the title.
func (s *Service) items(ctx context.Context) (map[string]media.Title, error) {
	catalog, err := s.library.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]media.Title{}
	for _, item := range catalog.Items {
		id := item.TMDBID()
		if id <= 0 {
			continue
		}
		t := media.Title{Kind: media.MediaMovie, TMDBID: id, Name: item.Name, Year: item.ProductionYear}
		if item.Type == media.Series {
			t.Kind = media.MediaSeries
		}
		for _, ref := range item.References {
			if ref.Type != media.Virtual {
				out[ref.ID+"/"+ref.ItemID] = t
			}
		}
	}
	return out, nil
}
