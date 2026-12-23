package web

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/daknoblo/MediaManager/internal/activity"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

func renderPage(t *testing.T, ctx context.Context, l Layout) string {
	t.Helper()
	var b bytes.Buffer
	if err := Page(l, templ.Raw("")).Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestHeaderShowsOneIndicatorAndNoLanguageControl(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "de"} {
		for _, severity := range []activity.Severity{"", activity.Warning, activity.Error} {
			html := renderPage(t, testContext(), Layout{T: catalog.For(locale), HealthSeverity: severity})
			if strings.Contains(html, "<select") {
				t.Fatal("the header must not offer a language override")
			}
			if strings.Count(html, `id="health-indicator"`) != 1 || strings.Count(html, `hx-get="/partials/health-indicator"`) != 1 {
				t.Fatal("responsive header must not duplicate the indicator or its polling")
			}
		}
	}
}

// The menu shows areas first and the pages of the open area below, and only
// what the account may open.
func TestNavigationIsGroupedByArea(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	section := func(html, start, end string) string {
		_, rest, _ := strings.Cut(html, start)
		part, _, _ := strings.Cut(rest, end)
		return part
	}
	user := WithViewer(context.Background(), Viewer{User: domain.User{ID: 2, Email: "user@example.com", Role: &domain.Role{}}})
	wisher := WithViewer(context.Background(), Viewer{User: domain.User{ID: 3, Email: "wisher@example.com", Role: &domain.Role{Permissions: []domain.Permission{domain.Wish}}}})
	for name, tc := range map[string]struct {
		ctx      context.Context
		active   string
		header   int // areas
		sub      []string
		noAccess []string
	}{
		"administrator":  {testContext(), NavUsers, 4, []string{"/logs", "/users", "/audit", "/settings"}, nil},
		"user, planning": {user, NavCalendar, 3, []string{"/watchlist", "/calendar", "/discover", "/suggestions", "/history", "/providers", "/providers/check"}, []string{"/wishes", "/gaps", "/stats", "/logs", "/users", "/settings", "/audit"}},
		"with wishes":    {wisher, NavWishes, 3, []string{"/watchlist", "/calendar", "/discover", "/suggestions", "/history", "/providers", "/providers/check", "/wishes"}, nil},
		"user, library":  {user, NavTitles, 3, []string{"/library", "/collection"}, nil},
		"start":          {user, NavStart, 3, nil, nil},
	} {
		html := renderPage(t, tc.ctx, Layout{T: catalog.For("en"), Active: tc.active})
		header := section(html, `class="hidden items-center gap-1 md:flex">`, "</nav>")
		if n := strings.Count(header, "<a "); n != tc.header || strings.Count(header, "nav-link-active") != 1 {
			t.Errorf("%s: %d areas in the header: %s", name, n, header)
		}
		sub := section(html, `class="sub-nav">`, "</nav>")
		if strings.Count(sub, "<a ") != len(tc.sub) {
			t.Errorf("%s: pages of the area: %s", name, sub)
		}
		panel := section(html, `class="nav-panel">`, "</nav>")
		for _, href := range tc.sub {
			if !strings.Contains(sub, `href="`+href+`"`) || !strings.Contains(panel, `href="`+href+`"`) {
				t.Errorf("%s: %s is missing in a menu", name, href)
			}
		}
		for _, href := range tc.noAccess {
			if strings.Contains(html, `href="`+href+`"`) {
				t.Errorf("%s: offers %s", name, href)
			}
		}
	}
}
