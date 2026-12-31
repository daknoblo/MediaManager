package fileops

import (
	"errors"
	"testing"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/connectors/sabnzbd"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// The decision is checked at what reaches SABnzbd, not only at what is returned.
func TestOnlyWhatIsAllowedReachesSABnzbd(t *testing.T) {
	sab := fakes.NewSAB()
	defer sab.Close()
	settings := config.Defaults()
	settings.Downloads.SABnzbd = config.ServiceSettings{URL: sab.URL, APIKey: fakes.SABKey}
	s := &Service{settings: func() config.Settings { return settings }}

	role := func(p ...domain.Permission) domain.User {
		return domain.User{ID: 1, Email: "a@example.com", Role: domain.RoleUser, Modules: p}
	}
	both := role(domain.Download, domain.Delete)
	program := domain.AgentActor(both, domain.Token{ID: 1, Modules: both.Modules})
	const changed = "changed"
	for _, c := range []struct {
		name                      string
		who                       domain.Actor
		whatIf, agents            bool
		submit, pause, take, wipe string
	}{
		{"nobody", domain.UserActor(role()), true, true, "no", "no", "no", "no"},
		{"loads", domain.UserActor(role(domain.Download)), false, true, changed, changed, changed, "no"},
		{"only deletes", domain.UserActor(role(domain.Delete)), false, true, "no", "no", "no", "no"},
		{"both", domain.UserActor(both), false, false, changed, changed, changed, changed},
		{"both, preview", domain.UserActor(both), true, true, WhatIf, WhatIf, WhatIf, WhatIf},
		{"program", program, false, false, changed, changed, changed, AgentsMayNotDelete},
		{"program that may delete", program, false, true, changed, changed, changed, changed},
		{"program, preview", program, true, true, WhatIf, WhatIf, WhatIf, WhatIf},
		{"the application", domain.SystemActor(), true, true, WhatIf, WhatIf, WhatIf, WhatIf},
	} {
		settings.Safety = config.SafetySettings{WhatIf: c.whatIf, AgentsMayDelete: c.agents}
		sab.Queue = []*fakes.Job{{ID: "a", Name: "A", Status: "Queued"}}
		sab.Adds, sab.Deleted = 0, nil
		check := func(action, want string, happened bool, reason string, err error) {
			t.Helper()
			got := reason
			switch {
			case errors.Is(err, domain.ErrForbidden):
				got = "no"
			case err != nil:
				t.Errorf("%s, %s: %v", c.name, action, err)
			case reason == "":
				got = changed
			}
			if got != want || happened != (want == changed) {
				t.Errorf("%s, %s: %q instead of %q, happened: %v", c.name, action, got, want, happened)
			}
		}
		ctx := t.Context()
		reason, err := s.Change(ctx, c.who, Pause, []string{"a"}, 0)
		check("pause", c.pause, sab.Queue[0].Status == "Paused", reason, err)
		_, reason, err = s.SubmitJob(ctx, c.who, sabnzbd.NewJob{Name: "B", File: "b.nzb", Category: "mediamanager", Data: []byte(fakes.NZB)})
		check("submit", c.submit, sab.Adds == 1, reason, err)
		reason, err = s.Take(ctx, c.who, Delete, []string{"a"}, nil)
		check("delete", c.wipe, len(sab.Deleted) == 1, reason, err)
		sab.Queue, sab.Deleted = []*fakes.Job{{ID: "a", Name: "A", Status: "Queued"}}, nil
		reason, err = s.Take(ctx, c.who, Remove, []string{"a"}, nil)
		check("remove", c.take, len(sab.Queue) == 0, reason, err)
		if len(sab.Deleted) != 0 {
			t.Errorf("%s: removing deleted files", c.name)
		}
	}
}
