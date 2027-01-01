package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// Programs can look for other words with the same rights and the same marks as people.
func TestProgramsSearchForOtherWords(t *testing.T) {
	f := newFixture(t, 0)
	f.prow.Set(func() {
		f.prow.Indexers[0].Named = []string{"House.of.Glass.2015.1080p.WEB.x264-GRP", "Glasshouse.2015.1080p.WEB.x264-GRP"}
	})
	session := f.connect(f.agentToken())
	ask := func(args map[string]any) (map[string]any, string, bool) {
		t.Helper()
		out, isError := call(t, session, "search_releases", args)
		raw, _ := json.Marshal(out)
		return out, string(raw), isError
	}
	out, raw, isError := ask(map[string]any{"type": "movie", "tmdb_id": 1, "term": "House of {Glass}", "remember_term": true})
	if isError || out["term"] != "House of Glass" || out["remembered_term"] != "House of Glass" || out["fitting"] != 1.0 || !strings.Contains(raw, `"asked_for":["House of Glass"]`) || !strings.Contains(raw, "ownTerm") {
		t.Errorf("%s", raw)
	}
	if releases := out["releases"].([]any); releases[0].(map[string]any)["fits"] != true || releases[1].(map[string]any)["fits"] != false {
		t.Errorf("%s", raw)
	}
	if out, raw, isError := ask(map[string]any{"type": "movie", "tmdb_id": 1, "reset_term": true, "again": true}); isError || out["remembered_term"] != nil || out["term"] != nil {
		t.Errorf("%s", raw)
	}
	for _, bad := range []map[string]any{
		{"type": "movie", "tmdb_id": 1, "term": "{}"}, {"type": "movie", "tmdb_id": 1, "remember_term": true}, {"type": "movie", "tmdb_id": 1, "term": "x y z", "reset_term": true},
		{"type": "movie"}, {"type": "movie", "tmdb_id": -1}, {"type": "movie", "tmdb_id": 1, "own_id": 1}, {"type": "movie", "own_id": -1}, {"type": "movie", "own_id": 99},
	} {
		if _, raw, isError := ask(bad); !isError {
			t.Errorf("%v: %s", bad, raw)
		}
	}
	reader := f.connect(f.token(f.account("reader@example.com", domain.RoleUser, domain.LibraryView), false, domain.LibraryView))
	if _, isError := call(t, reader, "search_releases", map[string]any{"type": "movie", "tmdb_id": 1, "term": "House"}); !isError {
		t.Error("a program that only reads searches")
	}

	// A title in a hidden folder that TMDB does not know does not exist for programs.
	own, err := f.st.AddOwnTitle(t.Context(), media.Title{Kind: media.MediaMovie, Name: "Concealed Voices"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, raw, isError := ask(map[string]any{"type": "movie", "own_id": -own.TMDBID}); !isError || strings.Contains(raw, "Voices") {
		t.Errorf("%s", raw)
	}
}
