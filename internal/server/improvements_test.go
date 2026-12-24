package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestImprovementsInTheInterface(t *testing.T) {
	f := newDownloadsFixture(t)
	f.prow.Set(func() { f.prow.Indexers[0].Size = 3e9 })
	st, ctx := testStore(f.Server), t.Context()
	folder := domain.Folder{Path: "movies", Role: domain.RoleMovies}
	var err error
	if folder.ID, err = st.AddFolder(ctx, folder, func([]domain.Folder) error { return nil }); err != nil {
		t.Fatal(err)
	}
	f.put(t, "movies/Glasshouse (2015).mkv", 1)
	at := filepath.Join(f.files.Root(), "movies/Glasshouse (2015).mkv")
	if err := os.Truncate(at, 9e9); err != nil { // sparse
		t.Fatal(err)
	}
	info, err := os.Stat(at)
	if err != nil {
		t.Fatal(err)
	}
	name := naming.Parse(folder.Role, "Glasshouse (2015).mkv")
	if err := st.SaveSeen(ctx, folder, naming.Version, []store.SeenFile{{Path: "Glasshouse (2015).mkv", Size: info.Size(), ModTime: info.ModTime().UnixNano(), Name: &name}}); err != nil {
		t.Fatal(err)
	}
	open, err := st.Unexamined(ctx, folder.ID, 99)
	if err != nil || len(open) != 1 {
		t.Fatal(open, err)
	}
	if err := st.SaveTechnical(ctx, open[0], domain.ProbeOK, "", 99, domain.Technical{Width: 1920, Height: 1080, Duration: 6000, Codec: "h264", Range: domain.RangeSDR}); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignFiles(ctx, &media.Title{Kind: media.MediaMovie, TMDBID: 7, Name: "Glasshouse", OriginalName: "Glasshouse", Year: 2015}, []store.Assignment{{FileID: open[0].ID}}); err != nil {
		t.Fatal(err)
	}

	if html := f.page(t, "/improvements", testAdmin); !strings.Contains(html, `data-survey="off"`) || !strings.Contains(html, "/settings/downloads#survey") {
		t.Error("nobody is told how to switch it on")
	}
	for value, want := range map[string]string{"0": "error=invalid", "501": "error=invalid", "x": "error=invalid", "10": "done=saved"} {
		if w := f.send("POST", "/settings/downloads/survey", testAdmin, url.Values{"enabled": {"1"}, "per_day": {value}}); !strings.HasSuffix(w.Header().Get("Location"), want) {
			t.Errorf("%s: %d %s", value, w.Code, w.Header().Get("Location"))
		}
	}

	html := f.runTasks(t, testAdmin, "/improvements", "data-improvement=")
	if !strings.Contains(html, `data-improvement="smaller"`) || !strings.Contains(html, "Glasshouse.2015.1080p.WEB.x264-GRP") || !strings.Contains(html, `name="purpose" value="smaller"`) {
		t.Error(html)
	}
	if html := f.page(t, "/", testAdmin); !strings.Contains(html, "data-improvements") {
		t.Error("the start page does not mention it")
	}
	f.sab.Set(func() {
		if f.sab.Adds != 0 {
			t.Error("something was loaded")
		}
	})
	if w := f.send("POST", "/improvements/dismiss", testAdmin, url.Values{"kind": {"movie"}, "id": {"7"}, "season": {"0"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/improvements?done=hidden" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if html := f.page(t, "/improvements", testAdmin); strings.Contains(html, "data-improvement=") {
		t.Error("it is still there")
	}
}
