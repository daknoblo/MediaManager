package main

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// seedAccounts adds invented people in every state the interface distinguishes.
func seedAccounts(ctx context.Context, st *store.Store) error {
	accounts := auth.NewAccounts(st, audit.New(st, nil))
	if err := accounts.EnsureAdmin(ctx, "admin@example.com"); err != nil {
		return err
	}
	system := domain.SystemActor()
	if err := accounts.CreateRole(ctx, system, "Curator", []domain.Permission{domain.Sort, domain.Download}); err != nil {
		return err
	}
	roles, err := accounts.Roles(ctx, system)
	if err != nil {
		return err
	}
	ids := map[string]*int64{}
	for _, r := range roles {
		ids[r.Name] = &r.ID
	}
	for _, u := range []struct {
		email, name string
		role        *int64
	}{
		{"user@example.com", "Robin Example", ids["User"]},
		{"curator@example.com", "Sam Example", ids["Curator"]},
		{"waiting@example.com", "", nil},
	} {
		if err := accounts.AddUser(ctx, system, u.email, u.name, u.role); err != nil {
			return err
		}
	}
	return nil
}
