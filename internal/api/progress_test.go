package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// Programs see the same chain as people, and what they can do next.
func TestProgramsFollowTheChain(t *testing.T) {
	f := newFixture(t, 0)
	f.safety(config.SafetySettings{})
	session := f.connect(f.agentToken())
	reader := f.connect(f.token(f.account("reader@example.com", domain.BuiltinAdmin), f.role("reader", "", domain.LibraryView), false))
	progress := func(who string) map[string]any {
		t.Helper()
		s := session
		if who == "reader" {
			s = reader
		}
		out, isError := call(t, s, "list_progress", nil)
		list, _ := out["progress"].([]any)
		if isError || len(list) != 1 {
			t.Fatalf("%s: %v", who, out)
		}
		return list[0].(map[string]any)
	}
	if out, _ := call(t, session, "list_progress", nil); len(out["progress"].([]any)) != 0 {
		t.Fatalf("something is going on already: %v", out)
	}
	found, _ := call(t, session, "search_releases", map[string]any{"type": "movie", "tmdb_id": 1})
	if p := progress("agent"); p["step"] != "choose" || p["mood"] != "asks" || p["next_operation"] != "get_search" || p["search_id"] != found["search_id"] {
		t.Errorf("after the search: %v", p)
	}
	if p := progress("reader"); p["state"] != "choose" || p["mood"] != "waits" || p["next_operation"] != nil || p["needs_permission"] != string(domain.Download) {
		t.Errorf("for a program that only reads: %v", p)
	}
	release := found["releases"].([]any)[0].(map[string]any)["release_id"]
	started, _ := call(t, session, "request_download", map[string]any{"release_id": release})
	wait(t, "handed over", func() bool { return progress("agent")["state"] == "inLine" })
	if p := progress("agent"); p["download_id"] != started["download_id"] || p["next_operation"] != "download_status" {
		t.Errorf("while loading: %v", p)
	}
	title, _ := call(t, reader, "get_title", map[string]any{"type": "movie", "tmdb_id": 1})
	raw, _ := json.Marshal(title)
	if !strings.Contains(string(raw), `"state":"inLine"`) || strings.Contains(string(raw), "owner@example.com") {
		t.Errorf("the title says something else, or who asked for it: %s", raw)
	}
}

func TestProgramsLearnNothingAboutHiddenDownloads(t *testing.T) {
	f := newFixture(t, 0)
	f.intake()
	out, isError := call(t, f.connect(f.agentToken()), "list_progress", nil)
	raw, _ := json.Marshal(out)
	if isError || strings.Contains(string(raw), "Concealed") || !strings.Contains(string(raw), "wouldSort") || !strings.Contains(string(raw), "what_if") {
		t.Errorf("%s", raw)
	}
}
