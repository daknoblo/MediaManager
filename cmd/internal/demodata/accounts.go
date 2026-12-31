package demodata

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
	for _, u := range []struct {
		email, name string
		role        domain.Role
		modules     []domain.Permission
	}{
		{"user@example.com", "Robin Example", domain.RoleUser, nil},
		{"curator@example.com", "Sam Example", domain.RoleUser, []domain.Permission{domain.Sort, domain.Download, domain.WishApprove}},
		{"wisher@example.com", "Kim Example", domain.RoleUser, []domain.Permission{domain.Wish}},
		{"waiting@example.com", "", domain.RoleNone, nil},
	} {
		if err := accounts.AddUser(ctx, system, u.email, domain.UserChange{Name: u.name, Role: u.role, Modules: u.modules}); err != nil {
			return err
		}
	}
	admin, err := st.UserByEmail(ctx, "admin@example.com")
	if err != nil {
		return err
	}
	return accounts.UpdateUser(ctx, system, admin.ID, domain.UserChange{Name: "Alex Example", Role: admin.Role})
}
