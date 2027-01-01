package agent

import (
	"github.com/daknoblo/MediaManager/internal/domain"
)

func words(list ...string) []any {
	out := make([]any, len(list))
	for i, w := range list {
		out[i] = w
	}
	return out
}

// operations is the complete list; nothing is offered elsewhere.
func (a *Service) operations() []*Op {
	kind := map[string][]any{"type": kinds}
	anyKind := map[string][]any{"type": kindsAny}
	return []*Op{
		define(Op{Name: "get_overview", Route: "GET /overview", Title: "Overview", Access: domain.LibraryView,
			Description: "Numbers of the library, downloads and connected services, the limits that apply to programs, and what this token may do. A good first call."}, nil, a.overview),
		define(Op{Name: "list_progress", Route: "GET /progress", Title: "What is on its way", Access: Approved,
			Description: "How far titles are on their way into the library, from what is wanted to what is there, with the reason if something is stuck and the operation that leads on. Without the permission library.view only the wishes of the owner of the token, which need wish."},
			map[string][]any{"mood": words("", "asks", "busy", "waits", "shown", "idle", "done")}, a.listProgress),
		define(Op{Name: "get_services", Route: "GET /services", Title: "Connected services", Access: domain.Download,
			Description: "Whether SABnzbd and Prowlarr answer, and how much of their limits the indexers have left. Look here before searching a lot."}, nil, a.services),

		define(Op{Name: "search_titles", Route: "GET /titles", Title: "Find titles", Access: Approved,
			Description: "Lists movies and series of the library, or looks any title up on TMDB (source tmdb). Other operations need the type and tmdb_id from here."},
			map[string][]any{"type": kindsAny, "source": words("", "library", "tmdb")}, a.searchTitles),
		define(Op{Name: "get_title", Route: "GET /titles/{type}/{tmdb_id}", Title: "One title", Access: Approved,
			Description: "Everything about one movie or series: seasons and what is there of them, gaps, files with their quality, downloads, and how far everything is on its way."}, kind, a.title),
		define(Op{Name: "list_gaps", Route: "GET /gaps", Title: "What is missing", Access: domain.LibraryView,
			Description: "Missing seasons, episodes and movies of a series of movies, without what people have hidden. MediaManager looks for some of them every day by itself and loads nothing: progress says if there is something to choose. Continue with search_releases."}, anyKind, a.listGaps),
		define(Op{Name: "list_files", Route: "GET /files", Title: "Files", Access: domain.LibraryView,
			Description: "Video files of the media folders with resolution, codec, dynamic range, audio and size."},
			map[string][]any{"show": words("", "versions", "profile", "review", "extras", "pending", "missing"), "sort": words("", "name", "size", "rate", "saving", "new")}, a.listFiles),
		define(Op{Name: "list_variants", Route: "GET /variants", Title: "Titles in several versions", Access: domain.LibraryView,
			Description: "Movies and episodes that exist more than once, with a suggestion which version could stay. preview_removal shows what deleting others would do."}, nil, a.listVariants),
		define(Op{Name: "list_review_items", Route: "GET /review", Title: "What needs a decision", Access: domain.LibraryView,
			Description: "Finished downloads MediaManager is not certain about, with what it suggests and what the library has already, and files of the library whose title could not be recognized."},
			map[string][]any{"what": words("", "files", "downloads", "certain", "waiting")}, a.listReview),
		define(Op{Name: "resolve_review_item", Route: "POST /review", Title: "Decide about a download or file", Access: domain.Sort, Writes: true,
			Description: "For a file of the library: says which title it belongs to, or that it is none; the file itself stays as it is. For a download: chooses the title, sorts it into the library or leaves it. If something would be deleted, nothing happens yet: the answer has a plan_id for execute_removal. For a title TMDB does not know it is the same, and calling this tool again with item_id and plan_id sorts it."},
			map[string][]any{"type": kindsAny, "action": words("", "sort", "keep"), "if_library_has_it": words("", "both", "replace", "discard")}, a.resolveReview),

		define(Op{Name: "search_releases", Route: "POST /searches", Title: "Search releases", Access: domain.Download, Also: []domain.Permission{domain.LibraryView}, Writes: true,
			Description: "Asks the indexers for releases of a title, season or episode and judges them with the quality profile. Loads nothing. If the answer is not complete after wait_seconds, ask get_task or get_search later."},
			map[string][]any{"type": kinds, "purpose": words("", "missing", "smaller", "better")}, a.searchReleases),
		define(Op{Name: "get_search", Route: "GET /searches/{search_id}", Title: "Result of a search", Access: domain.Download, Also: []domain.Permission{domain.LibraryView},
			Description: "State and releases of an earlier search."}, nil, a.getSearch),
		define(Op{Name: "list_improvements", Route: "GET /improvements", Title: "What could be smaller or better", Access: domain.Download, Also: []domain.Permission{domain.LibraryView},
			Description: "What the scheduled check of the library has found so far: releases that would take less space or have a better quality than what is there, with reasons. Nothing of it is loaded. Continue with search_releases for the title and purpose, because offers get old."},
			map[string][]any{"purpose": words("", "smaller", "better")}, a.listImprovements),
		define(Op{Name: "request_download", Route: "POST /downloads", Title: "Load a release", Access: domain.Download, Writes: true,
			Description: "Hands one release over to SABnzbd. Only call this if a person asked for this download. Calling it twice loads it once. In preview mode nothing happens and the answer says so."}, nil, a.requestDownload),
		define(Op{Name: "list_downloads", Route: "GET /downloads", Title: "Downloads", Access: domain.LibraryView,
			Description: "The queue of SABnzbd with speed and remaining size, and downloads requested through MediaManager."}, nil, a.listDownloads),
		define(Op{Name: "download_status", Route: "GET /downloads/{download_id}", Title: "One download", Access: domain.LibraryView,
			Description: "State and progress of one download."}, nil, a.downloadStatus),
		define(Op{Name: "control_download", Route: "POST /downloads/control", Title: "Control downloads", Access: domain.Download, Writes: true, Destructive: true,
			Description: "Pauses, resumes, prioritizes or removes a job, or pauses, resumes, prioritizes or removes the whole queue. Files that were loaded stay; preview_removal deletes them as well."},
			map[string][]any{"action": words("pause", "resume", "priority", "remove", "retry"), "priority": words("", "low", "normal", "high", "force")}, a.controlDownload),
		define(Op{Name: "preview_removal", Route: "POST /removals", Title: "Preview deleting", Access: domain.Delete, Writes: true,
			Description: "Shows what deleting up to 20 downloads together with their files (needs the permission download as well), or up to 20 versions of titles, would do. Changes nothing. Show the result to a person before calling execute_removal: what is deleted is gone for good."}, nil, a.previewRemoval),
		define(Op{Name: "execute_removal", Route: "POST /removals/{plan_id}", Title: "Delete", Access: domain.Delete, Writes: true, Destructive: true,
			Description: "Carries out exactly what preview_removal or resolve_review_item has shown, at once and for good. Without the setting that allows programs to delete, and in preview mode, nothing happens and the answer says so."}, nil, a.executeRemoval),

		define(Op{Name: "start_scan", Route: "POST /scans", Title: "Start a scan", Access: domain.Sort, Writes: true,
			Description: "Compares the library with TMDB or reads the media folders. Returns a task_id for get_task."},
			map[string][]any{"what": words("library", "folders")}, a.startScan),
		define(Op{Name: "get_task", Route: "GET /tasks/{task_id}", Title: "State of a task", Access: domain.LibraryView,
			Description: "State of a scan, search, download or change of files started earlier."}, nil, a.getTask),

		define(Op{Name: "get_calendar", Route: "GET /calendar", Title: "Calendar", Access: Approved,
			Description: "Coming episodes and movies: of the library with the permission library.view, or for the owner of a token for personal data."},
			map[string][]any{"type": kindsAny, "scope": words("", "library", "mine", "all"), "days": {0, 30, 90, 365}}, a.calendar),
		define(Op{Name: "list_watchlist", Route: "GET /watchlist", Title: "Watchlist", Access: Personal,
			Description: "The personal list of the owner of the token."},
			map[string][]any{"status": words("", "planned", "watching", "watched", "dropped")}, a.listWatchlist),
		define(Op{Name: "set_watch_status", Route: "POST /watchlist", Title: "Change the watchlist", Access: Personal, Writes: true,
			Description: "Puts a title on the list of the owner of the token, changes its status or removes it."},
			map[string][]any{"type": kinds, "status": words("", "planned", "watching", "watched", "dropped")}, a.setStatus),
		define(Op{Name: "list_suggestions", Route: "GET /suggestions", Title: "Suggestions", Access: Personal,
			Description: "What the owner of the token could watch next, with reasons."}, anyKind, a.listSuggestions),

		define(Op{Name: "list_wishes", Route: "GET /wishes", Title: "Wishes", Access: Approved,
			Description: "Titles the owner of the token asked for, which needs the permission wish, or the requests of everybody, which needs wish.approve."},
			map[string][]any{"scope": words("", "mine", "requests"), "state": words("", "open", "approved", "rejected", "fulfilled")}, a.listWishes),
		define(Op{Name: "create_wish", Route: "POST /wishes", Title: "Wish for a title", Access: domain.Wish, Writes: true,
			Description: "Asks for a title or season in the name of the owner of the token. Somebody has to approve it."}, kind, a.createWish),
		define(Op{Name: "decide_wish", Route: "POST /wishes/{wish_id}", Title: "Decide about a wish", Access: domain.WishApprove, Writes: true,
			Description: "Approves or rejects a wish. Approving starts a search, but no download."}, nil, a.decideWish),
	}
}
