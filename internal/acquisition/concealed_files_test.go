package acquisition

import (
	"net/url"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

func ordered(t *testing.T, f *fixture, who domain.Actor, r SearchRequest) Download {
	t.Helper()
	res := f.search(who, r)
	if len(res.Offers) == 0 {
		t.Fatalf("nothing found %+v", res.Search)
	}
	receipt, err := f.Confirm(t.Context(), who, res.Offers[0].ID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return f.download(receipt.Download)
}

func arrived(t *testing.T, f *fixture, d Download, storage string) {
	t.Helper()
	ok, err := f.st.MoveDownload(t.Context(), d.ID, []domain.DownloadState{d.State}, store.DownloadChange{State: domain.DownloadDone, Storage: storage, Percent: 100, Checks: -1})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
}

// What waits in a download folder for a hidden series does not make the series public.
func TestAConcealedDownloadLeavesItsTitleConcealed(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{false, true} {
		f := newFixture(t, surveyIndexer())
		f.prow.Answer = func(q url.Values) []fakes.Offer {
			return []fakes.Offer{{Name: "Neon.Harbour.S01.2160p.WEB.x265-GRP", Size: 9e9}}
		}
		f.file("private", domain.RoleSeries, true, "Neon Harbour/Season 1/Neon Harbour S01E01.mkv", media.MediaSeries, 1, 4, 1080, "en")
		if pending {
			d := ordered(t, f, f.admin, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 1}})
			arrived(t, f, d, "/data/loading/Neon.Harbour.S01.2160p.WEB.x265-GRP")
			f.file("loading", domain.RoleDownload, false, "Neon.Harbour.S01.2160p.WEB.x265-GRP/Neon.Harbour.S01E01.mkv", media.MediaSeries, 1, 9, 2160, "en")
		}
		h, _ := f.files.Hidden(t.Context())
		id, err := f.StartSearch(t.Context(), f.admin, SearchRequest{Kind: media.MediaSeries, TMDBID: 1, Scope: domain.Scope{Season: 2}})
		if err != nil {
			t.Fatal(err)
		}
		q, _ := f.st.Search(t.Context(), id)
		seen, _ := f.SearchList(t.Context(), f.loader, 50)
		trail, _ := f.Trail(t.Context(), f.viewer, "", 0)
		if !h.Titles[media.Key(media.MediaSeries, 1)] || !q.Concealed || len(seen) != 0 || len(trail.Searches) != 0 {
			t.Errorf("with a waiting file %v: hidden %v, concealed %v, others see %d searches and %d in the progress", pending, h.Titles, q.Concealed, len(seen), len(trail.Searches))
		}
	}
}

// The same path was used before: what is there now is not older because of that.
func TestAReusedPlaceIsNoOlder(t *testing.T) {
	t.Parallel()
	const release = "Glasshouse.2015.1080p.WEB.x264-GRP"
	for _, before := range []bool{false, true} {
		f := newFixture(t)
		f.file("private", domain.RoleMovies, true, "Glasshouse (2015).mkv", media.MediaMovie, 1, 30, 720, "de")
		var old int64
		if before {
			old = f.file("loading", domain.RoleDownload, false, release+"/a.mkv", media.MediaMovie, 1, 7, 1080, "de")
			if err := f.st.FileGone(t.Context(), 2, release+"/a.mkv"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		d := ordered(t, f, f.admin, SearchRequest{Kind: media.MediaMovie, TMDBID: 1})
		time.Sleep(20 * time.Millisecond)
		if before { // what was loaded now, as a scan stores it
			if err := f.st.SaveSeen(t.Context(), domain.Folder{ID: 2, Path: "loading", Role: domain.RoleDownload}, naming.Version, []store.SeenFile{{ID: old, Path: release + "/a.mkv", Size: 9e9, ModTime: 2, Changed: true}}); err != nil {
				t.Fatal(err)
			}
		} else {
			f.file("loading", domain.RoleDownload, false, release+"/a.mkv", media.MediaMovie, 1, 9, 1080, "de")
		}
		arrived(t, f, f.download(d.ID), "/elsewhere/"+release)
		l, err := f.files.Files(t.Context(), f.viewer, inventory.FileQuery{})
		if err != nil || !d.Concealed || l.Total != 0 {
			t.Errorf("used before %v: a viewer sees %d files, %v", before, l.Total, err)
		}
	}
}
