package web

import (
	"context"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// navItem is one page of the navigation. need is empty for pages every account
// may open.
type navItem struct {
	id, href, label string
	need            domain.Permission
	or              domain.Permission // opens the page as well
	when            func(Viewer) bool // leaves out what is of no use at the moment
}

// navArea groups pages. The menu shows the areas; the pages of the open area
// follow in a second row. The areas follow the way of a title: what I want to see, what is
// coming in, what is there, and whether everything works.
type navArea struct {
	id, label string
	items     []navItem
}

var navAreas = []navArea{
	{"start", "nav.start", []navItem{
		{id: NavStart, href: "/", label: "nav.start"},
	}},
	{"planning", "nav.planning", []navItem{
		{id: NavDiscover, href: "/discover", label: "nav.discover"},
		{id: NavSuggestions, href: "/suggestions", label: "nav.suggestions"},
		{id: NavWatchlist, href: "/watchlist", label: "nav.watchlist"},
		{id: NavCalendar, href: "/calendar", label: "nav.calendar"},
		{id: NavHistory, href: "/history", label: "nav.history"},
		{id: NavProviders, href: "/providers", label: "nav.providers"},
		{id: NavCheck, href: "/providers/check", label: "nav.check"},
	}},
	{"incoming", "nav.incoming", []navItem{
		{id: NavProgress, href: "/progress", label: "nav.progress", need: domain.LibraryView},
		{id: NavWishes, href: "/wishes", label: "nav.wishes", need: domain.Wish, or: domain.WishApprove},
		{id: NavDashboard, href: "/gaps", label: "nav.gaps", need: domain.LibraryView},
		{id: NavCollection, href: "/collection", label: "sources.collection"},
		{id: NavReleases, href: "/releases", label: "nav.releases", need: domain.Download},
		{id: NavDownloads, href: "/downloads", label: "nav.queue", need: domain.LibraryView},
		{id: NavIntake, href: "/intake", label: "nav.review", need: domain.LibraryView},
	}},
	{"library", "nav.library", []navItem{
		{id: NavTitles, href: "/library", label: "nav.titles"},
		{id: NavFiles, href: "/files", label: "nav.files", need: domain.LibraryView},
		{id: NavVersions, href: "/versions", label: "nav.versions", need: domain.LibraryView},
		{id: NavImprovements, href: "/improvements", label: "nav.improvements", need: domain.Download},
		{id: NavCleanup, href: "/cleanup", label: "nav.cleanup", need: domain.LibraryView},
		{id: NavChanges, href: "/changes", label: "nav.changes", need: domain.LibraryView},
		{id: NavStats, href: "/stats", label: "nav.stats", need: domain.LibraryView},
	}},
	{"admin", "nav.admin", []navItem{
		{id: NavLogs, href: "/logs", label: "nav.logs", need: domain.LibraryView},
		{id: NavCompare, href: "/intake/compare", label: "nav.compare", need: domain.LibraryView, when: func(v Viewer) bool { return v.Trial }},
		{id: NavUsers, href: "/users", label: "nav.users", need: domain.Users},
		{id: NavAudit, href: "/audit", label: "nav.audit", need: domain.Settings},
		{id: NavSettings, href: "/settings", label: "nav.settings", need: domain.Settings},
	}},
}

var accountArea = navArea{"account", "nav.account", []navItem{
	{id: NavProfile, href: "/profile", label: "profile.title"},
	{id: NavAbout, href: "/about", label: "nav.about"},
}}

// visible returns the pages of an area the viewer may open.
func (a navArea) visible(ctx context.Context) []navItem {
	var out []navItem
	for _, item := range a.items {
		if item.when != nil && !item.when(viewer(ctx)) {
			continue
		}
		if item.need == "" || Can(ctx, item.need) || (item.or != "" && Can(ctx, item.or)) {
			out = append(out, item)
		}
	}
	return out
}

func (a navArea) contains(active string) bool {
	for _, item := range a.items {
		if item.id == active {
			return true
		}
	}
	return false
}

// openArea returns the area of the active page.
func openArea(active string) (navArea, bool) {
	for _, area := range append([]navArea{accountArea}, navAreas...) {
		if area.contains(active) {
			return area, true
		}
	}
	return navArea{}, false
}

// openPages returns the pages of the area of the active page.
func openPages(ctx context.Context, active string) []navItem {
	area, _ := openArea(active)
	return area.visible(ctx)
}

// currentArea says what the tab of the open area stands for: the page itself if it is the
// only one, or else a group with the page in it.
func currentArea(items []navItem) string {
	if len(items) == 1 {
		return "page"
	}
	return "true"
}
