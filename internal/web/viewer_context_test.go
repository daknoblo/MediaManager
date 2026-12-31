package web

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// testContext renders components as an administrator sees them.
func testContext() context.Context {
	admin := domain.User{ID: 1, Email: "admin@example.com", Role: domain.RoleAdmin}
	return WithViewer(context.Background(), Viewer{User: admin})
}
