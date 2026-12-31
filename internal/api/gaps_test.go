package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

// Programs do not count what people have hidden, and can ask what that is.
func TestProgramsLeaveHiddenGapsAlone(t *testing.T) {
	f := newFixture(t, 0)
	ctx := t.Context()
	if err := f.st.MutateVirtual(ctx, media.VirtualEntry{Type: media.Series, TMDBID: 5, Title: "Harbour"}, false); err != nil {
		t.Fatal(err)
	}
	_, revision, err := f.st.VirtualEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	season := 2
	id, err := f.st.StartScanRun(ctx)
	if err == nil {
		err = f.st.PublishScan(ctx, id, []media.Finding{{Kind: media.KindMissingEpisodes, MediaType: media.MediaSeries, TMDBID: 5, Title: "Harbour", SeasonNumber: &season, Details: `{"seasonNumber":2,"episodeCount":8,"missingEpisodes":[3,4,5]}`}}, nil, nil, nil, media.RunMetadata{Revision: revision})
	}
	if err == nil {
		err = f.st.HideGaps(ctx, []store.HiddenGap{{Kind: media.MediaSeries, TMDBID: 5, Season: 2, Episode: 4, Name: "Harbour", Reason: "seen"}, {Kind: media.MediaMovie, TMDBID: 2, Season: media.AllOf, Episode: media.AllOf, Name: "Concealed"}})
	}
	if err != nil {
		t.Fatal(err)
	}
	f.addFile("hidden", true, "Concealed (2015)/Concealed (2015).mkv", 2)
	reader := f.connect(f.token(f.account("reader@example.com", domain.RoleUser, domain.LibraryView), false, domain.LibraryView))
	list := func(args map[string]any) string {
		t.Helper()
		out, isError := call(t, reader, "list_gaps", args)
		raw, _ := json.Marshal(out)
		if isError {
			t.Fatalf("%s", raw)
		}
		return string(raw)
	}
	if raw := list(nil); !strings.Contains(raw, "[3,5]") || strings.Contains(raw, "seen") {
		t.Errorf("%s", raw)
	}
	raw := list(map[string]any{"hidden": true, "type": "series"})
	if !strings.Contains(raw, `"episode":4`) || !strings.Contains(raw, `"reason":"seen"`) || !strings.Contains(raw, `"total":1`) || !strings.Contains(raw, `"gaps":[]`) {
		t.Errorf("%s", raw)
	}
	// Programs do not hear of titles that are in folders for administrators only.
	if raw := list(map[string]any{"hidden": true}); strings.Contains(raw, "Concealed") {
		t.Errorf("%s", raw)
	}
}
