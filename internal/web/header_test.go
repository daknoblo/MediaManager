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
			html := renderPage(t, testContext(), Layout{T: catalog.For(locale), Ring: Ring{Severity: severity}})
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
	user := WithViewer(context.Background(), Viewer{User: domain.User{ID: 2, Email: "user@example.com", Role: domain.RoleUser}})
	wisher := WithViewer(context.Background(), Viewer{User: domain.User{ID: 3, Email: "wisher@example.com", Role: domain.RoleUser, Modules: []domain.Permission{domain.Wish}}})
	for name, tc := range map[string]struct {
		ctx      context.Context
		active   string
		header   int // areas
		sub      []string
		noAccess []string
	}{
		"administrator":  {testContext(), NavUsers, 5, []string{"/logs", "/users", "/audit", "/settings"}, nil},
		"user, planning": {user, NavCalendar, 3, []string{"/watchlist", "/calendar", "/discover", "/suggestions", "/history", "/providers", "/providers/check"}, []string{"/wishes", "/gaps", "/stats", "/logs", "/users", "/settings", "/audit"}},
		"with wishes":    {wisher, NavWishes, 3, []string{"/watchlist", "/calendar", "/discover", "/suggestions", "/history", "/providers", "/providers/check", "/wishes"}, nil},
		"user, library":  {user, NavTitles, 3, []string{"/library", "/collection"}, nil},
		"start":          {user, NavStart, 3, nil, nil},
		"account":        {user, NavProfile, 3, []string{"/profile", "/about"}, nil},
	} {
		html := renderPage(t, tc.ctx, Layout{T: catalog.For("en"), Active: tc.active})
		areas := section(html, `class="area-nav">`, "</nav>")
		current := 1
		if tc.active == NavProfile {
			current = 0
		}
		if n := strings.Count(areas, "<a "); n != tc.header || strings.Count(areas, "aria-current=") != current {
			t.Errorf("%s: %d areas: %s", name, n, areas)
		}
		// The funnel only leads to pages of an open area.
		if open := strings.Contains(areas, "area-tab-open"); open != (tc.sub != nil && tc.active != NavProfile) {
			t.Errorf("%s: funnel: %v", name, open)
		}
		if single := strings.Contains(html, "main-nav-single"); single != (tc.sub == nil) {
			t.Errorf("%s: one row only: %v", name, single)
		}
		sub := section(html, `class="sub-nav`, "</nav>")
		if strings.Count(sub, `aria-current="page"`) != min(1, len(tc.sub)) {
			t.Errorf("%s: current page: %s", name, sub)
		}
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

func TestRingTellsWhatRuns(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		ring    Ring
		has     []string
		missing []string
	}{
		"idle": {Ring{}, []string{`href="/logs"`, `title="Gerade läuft nichts"`}, []string{"data-health", "data-work", "<text", "ring-turning"}},
		"known extent before unknown": {Ring{Works: []Work{{WorkSort, -1}, {WorkDownloads, 40}, {WorkScan, 90}}},
			[]string{`data-work="downloads"`, `stroke-dasharray="40 100"`, ">40</text>", "Dateien werden einsortiert · Downloads laufen 40 % · Lücken werden geprüft 90 %"}, []string{"ring-turning"}},
		"unknown extent": {Ring{Works: []Work{{WorkSearch, -1}}}, []string{`data-work="search"`, "ring-turning"}, []string{"<text", " %"}},
		"warning keeps the progress": {Ring{Severity: activity.Warning, Works: []Work{{WorkScan, 25}}},
			[]string{`data-health="warning"`, `href="/logs#diagnostics"`, "text-amber-400", `stroke-dasharray="25 100"`, "Lücken werden geprüft 25 %"}, []string{"<text"}},
		"error": {Ring{Severity: activity.Error}, []string{`data-health="error"`, "text-rose-400"}, []string{"data-work"}},
	} {
		var b bytes.Buffer
		if err := ActivityRing(catalog.For("de"), tc.ring).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		for _, v := range tc.has {
			if !strings.Contains(b.String(), v) {
				t.Errorf("%s: %s is missing: %s", name, v, b.String())
			}
		}
		for _, v := range tc.missing {
			if strings.Contains(b.String(), v) {
				t.Errorf("%s: %s: %s", name, v, b.String())
			}
		}
	}
}
