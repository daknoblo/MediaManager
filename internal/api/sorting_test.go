//go:build unix

package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/agent"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

func (f *fixture) put(name string, size int) {
	f.t.Helper()
	at := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(strings.Repeat(name+"\n", size)), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) exists(name string) bool {
	_, err := os.Stat(filepath.Join(f.root, name))
	return err == nil
}

// intake has downloads in a visible and a hidden folder and movies in the library.
func (f *fixture) intake() {
	f.t.Helper()
	f.put("in/Glasshouse.2015.2160p.WEB.x265-GRP/Glasshouse.2015.2160p.WEB.x265-GRP.mkv", 40)
	f.put("in/Glasshouse.2015.2160p.WEB.x265-GRP/Sample/sample.mkv", 1)
	f.put("in/Elsewhere.2015.1080p-GRP.mkv", 50)
	f.put("gate/Concealed.2015.1080p-GRP.mkv", 60)
	f.put("films/Glasshouse (2015)/Glasshouse.2015.720p.mkv", 30)
	f.put("films/Glasshouse (2015)/Glasshouse.2015.1080p.mkv", 35)
	for _, d := range []struct {
		path   string
		role   domain.FolderRole
		hidden bool
	}{{"in", domain.RoleDownload, false}, {"gate", domain.RoleDownload, true}, {"films", domain.RoleMovies, false}} {
		if _, err := f.files.AddFolder(f.t.Context(), f.admin, d.path, d.role, d.hidden); err != nil {
			f.t.Fatal(err)
		}
	}
	wait(f.t, "scanned", func() bool {
		list, err := f.st.Files(f.t.Context())
		return err == nil && slices.ContainsFunc(list, func(x *domain.File) bool { return x.TMDBID == 1 && x.Probe == domain.ProbeOK })
	})
	for range 2 {
		if err := f.sorter.Look(f.t.Context()); err != nil {
			f.t.Fatal(err)
		}
		f.ahead.Add(int64(11 * time.Minute))
	}
	if err := f.sorter.Look(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) safety(v config.SafetySettings) {
	f.t.Helper()
	if _, err := f.cfg.UpdateGlobals(func(c *config.Settings) error { c.Safety = v; return nil }); err != nil {
		f.t.Fatal(err)
	}
}

func TestProgramsDecideAboutDownloads(t *testing.T) {
	f := newFixture(t, 0)
	f.intake()
	session := f.connect(f.agentToken())
	use := func(name string, args map[string]any) map[string]any {
		t.Helper()
		out, isError := call(t, session, name, args)
		if raw, _ := json.Marshal(out); isError {
			t.Fatalf("%s: %s", name, raw)
		} else if strings.Contains(string(raw), "gate/") || strings.Contains(string(raw), "Concealed") {
			t.Errorf("%s shows hidden files: %s", name, raw)
		}
		return out
	}
	items := map[string]map[string]any{}
	for _, what := range []string{"", "downloads", "certain", "waiting"} {
		for _, x := range use("list_review_items", map[string]any{"what": what})["downloads"].([]any) {
			x := x.(map[string]any)
			items[x["name"].(string)] = x
		}
	}
	house, other := items["Glasshouse.2015.2160p.WEB.x265-GRP"], items["Elsewhere.2015.1080p-GRP.mkv"]
	if len(items) != 2 || house["state"] != "review" || other["state"] != "certain" {
		t.Fatalf("%v", items)
	}
	// Whatever a program guesses about hidden entries looks like nothing.
	for id := 1; id < 9; id++ {
		if float64(id) == house["item_id"] || float64(id) == other["item_id"] {
			continue
		}
		if out, isError := call(t, session, "resolve_review_item", map[string]any{"item_id": id, "action": "keep"}); !isError || errorCode(out) != agent.CodeNotFound {
			t.Errorf("item %d: %v", id, out)
		}
	}

	sortOther := map[string]any{"item_id": other["item_id"], "action": "sort"}
	target := "films/Elsewhere (2015)/Elsewhere.2015.1080p-GRP.mkv"
	out := use("resolve_review_item", sortOther)["download"].(map[string]any)
	if out["executed"] != false || out["reason"] != fileops.WhatIf || len(out["preview"].([]any)) == 0 || f.exists(target) {
		t.Fatalf("in preview mode: %v", out)
	}
	if use("get_overview", nil)["limits"].(map[string]any)["what_if"] != true {
		t.Error("the overview does not say that the preview mode is on")
	}
	f.safety(config.SafetySettings{})
	out = use("resolve_review_item", sortOther)["download"].(map[string]any)
	if out["executed"] != true || out["task_id"] == nil {
		t.Fatalf("sorting: %v", out)
	}
	wait(t, "sorted", func() bool { return use("get_task", map[string]any{"task_id": out["task_id"]})["state"] == "done" })
	if !f.exists(target) || f.exists("in/Elsewhere.2015.1080p-GRP.mkv") {
		t.Fatal("the file is not where it should be")
	}

	// What the library has already needs a choice, and deleting needs more than sorting.
	sortHouse := map[string]any{"item_id": house["item_id"], "action": "sort"}
	if out, isError := call(t, session, "resolve_review_item", sortHouse); !isError || errorCode(out) != agent.CodeInvalid {
		t.Errorf("without a choice: %v", out)
	}
	sortHouse["if_library_has_it"] = "replace"
	if out, isError := call(t, session, "resolve_review_item", sortHouse); !isError || errorCode(out) != agent.CodeForbidden {
		t.Errorf("replacing without the permission to delete: %v", out)
	}
	sortHouse["if_library_has_it"] = "both"
	out = use("resolve_review_item", sortHouse)["download"].(map[string]any)
	wait(t, "sorted", func() bool { return use("get_task", map[string]any{"task_id": out["task_id"]})["state"] == "done" })
	if !f.exists("films/Glasshouse (2015)/Glasshouse.2015.2160p.WEB.x265-GRP.mkv") || !f.exists("films/Glasshouse (2015)/Glasshouse.2015.720p.mkv") || !f.exists("in/Glasshouse.2015.2160p.WEB.x265-GRP/Sample/sample.mkv") {
		t.Fatal("a program without the permission deleted something, or nothing was sorted")
	}
}

// A program can name what TMDB does not know, by the same rules as a person.
func TestProgramsNameWhatTMDBDoesNotKnow(t *testing.T) {
	f := newFixture(t, 0)
	f.put("in/Quarry.Evenings.mkv", 40)
	f.intake()
	f.safety(config.SafetySettings{})
	session := f.connect(f.agentToken())
	var item any
	list, _ := call(t, session, "list_review_items", map[string]any{"what": "downloads"})
	for _, x := range list["downloads"].([]any) {
		if x := x.(map[string]any); x["name"] == "Quarry.Evenings.mkv" {
			item = x["item_id"]
		}
	}
	if item == nil {
		t.Fatalf("%v", list)
	}
	for name, args := range map[string]map[string]any{
		"both":        {"own_title": "Quarry Evenings", "type": "movie", "tmdb_id": 1},
		"no kind":     {"own_title": "Quarry Evenings"},
		"no title":    {"documentary": true, "type": "movie"},
		"no folder":   {"own_title": "Quarry Evenings", "type": "series"},
		"a strange":   {"own_title": "..", "type": "movie"},
		"a directory": {"own_title": "Quarry Evenings", "type": "movie", "action": "sort", "directory": "../elsewhere"},
	} {
		args["item_id"] = item
		if out, isError := call(t, session, "resolve_review_item", args); !isError || errorCode(out) != agent.CodeInvalid {
			t.Errorf("%s: %v", name, out)
		}
	}
	out, isError := call(t, session, "resolve_review_item", map[string]any{"item_id": item, "own_title": "Quarry Evenings", "type": "movie", "year": 1961, "action": "sort"})
	if isError {
		t.Fatalf("%v", out)
	}
	target := "films/Quarry Evenings (1961)/Quarry.Evenings.mkv"
	// Nobody has seen yet where it goes.
	for name, args := range map[string]map[string]any{"another entry": {"item_id": 9999}, "something else as well": {"item_id": item, "directory": "Elsewhere"}} {
		args["plan_id"] = out["download"].(map[string]any)["plan_id"]
		if out, isError := call(t, session, "resolve_review_item", args); !isError {
			t.Errorf("%s: %v", name, out)
		}
	}
	d := out["download"].(map[string]any)
	if d["executed"] != false || d["plan_id"] == nil || d["preview"].([]any)[0].(map[string]any)["to"] != target || !f.exists("in/Quarry.Evenings.mkv") {
		t.Fatalf("%v", d)
	}
	if out, isError := call(t, session, "resolve_review_item", map[string]any{"item_id": item, "plan_id": d["plan_id"]}); isError || out["download"].(map[string]any)["executed"] != true {
		t.Fatalf("%v", out)
	}
	wait(t, "sorted", func() bool { return f.exists(target) && !f.exists("in/Quarry.Evenings.mkv") })
	wait(t, "a title", func() bool {
		out, _ := call(t, session, "search_titles", map[string]any{"source": "library", "query": "Quarry"})
		titles, _ := out["titles"].([]any)
		if len(titles) != 1 {
			return false
		}
		v := titles[0].(map[string]any)
		title, _ := v["title"].(map[string]any)
		if title == nil {
			title = v
		}
		return title["tmdb_id"] == 0.0 && title["own_id"].(float64) > 0
	})
}

func TestProgramsDeleteVersionsOnlyIfAllowedAndNeverTheLast(t *testing.T) {
	f := newFixture(t, 0)
	f.intake()
	files, err := f.st.Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, x := range files {
		ids[filepath.Base(x.Path)] = x.ID
	}
	small, large := ids["Glasshouse.2015.720p.mkv"], ids["Glasshouse.2015.1080p.mkv"]
	normal := f.connect(f.agentToken())
	if out, isError := call(t, normal, "preview_removal", map[string]any{"file_ids": []any{small}}); !isError || errorCode(out) != agent.CodeForbidden {
		t.Fatalf("the role for programs may not delete: %v", out)
	}
	session := f.connect(f.token(f.account("second@example.com", domain.RoleAdmin), false, domain.Modules...))
	path := "films/Glasshouse (2015)/Glasshouse.2015.720p.mkv"
	remove := func() map[string]any {
		t.Helper()
		plan, isError := call(t, session, "preview_removal", map[string]any{"file_ids": []any{small}})
		if isError || len(plan["files"].([]any)) == 0 {
			t.Fatalf("preview: %v", plan)
		}
		if out, isError := call(t, normal, "execute_removal", map[string]any{"plan_id": plan["plan_id"]}); !isError {
			t.Fatalf("somebody else executed the plan: %v", out)
		}
		out, isError := call(t, session, "execute_removal", map[string]any{"plan_id": plan["plan_id"]})
		if isError {
			t.Fatalf("execute: %v", out)
		}
		return out
	}
	for reason, v := range map[string]config.SafetySettings{fileops.WhatIf: {WhatIf: true, AgentsMayDelete: true}, fileops.AgentsMayNotDelete: {}} {
		f.safety(v)
		if out := remove(); out["executed"] != false || out["reason"] != reason || !f.exists(path) {
			t.Fatalf("%s: %v", reason, out)
		}
	}
	f.safety(config.SafetySettings{AgentsMayDelete: true})
	if out, isError := call(t, session, "preview_removal", map[string]any{"file_ids": []any{small, large}}); !isError || errorCode(out) != agent.CodeConflict {
		t.Fatalf("all versions: %v", out)
	}
	out := remove()
	wait(t, "deleted", func() bool { return !f.exists(path) })
	wait(t, "finished", func() bool {
		task, _ := call(t, session, "get_task", map[string]any{"task_id": out["task_id"]})
		return task["state"] == "done"
	})
	if out, isError := call(t, session, "preview_removal", map[string]any{"file_ids": []any{large}}); !isError {
		t.Fatalf("the last version: %v", out)
	}
	if !f.exists("films/Glasshouse (2015)/Glasshouse.2015.1080p.mkv") {
		t.Fatal("the last version is gone")
	}
}

// Programs see that the years contradict each other, and get no further than a person.
func TestProgramsCannotTakeARemakeForAVersion(t *testing.T) {
	f := newFixture(t, 0)
	f.put("films/Glasshouse (2015)/Glasshouse.1998.720p.mkv", 20)
	f.intake()
	files, err := f.st.Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var remake int64
	for _, x := range files {
		if strings.Contains(x.Path, "1998") {
			remake = x.ID
		}
	}
	f.safety(config.SafetySettings{AgentsMayDelete: true})
	session := f.connect(f.token(f.account("second@example.com", domain.RoleAdmin), false, domain.Modules...))
	out, _ := call(t, session, "list_review_items", map[string]any{"what": "files"})
	if raw, _ := json.Marshal(out["items"]); !strings.Contains(string(raw), `"reason":"otherYear"`) || !strings.Contains(string(raw), "Glasshouse.1998") {
		t.Errorf("unclear files: %s", raw)
	}
	// Even if a person says that it is the same movie.
	if err := f.st.AssignFiles(t.Context(), &media.Title{Kind: media.MediaMovie, TMDBID: 1, Name: "Glasshouse", Year: 2015}, []store.Assignment{{FileID: remake}}); err != nil {
		t.Fatal(err)
	}
	out, _ = call(t, session, "list_variants", nil)
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "Glasshouse.1998") || !strings.Contains(string(raw), "Glasshouse.2015") {
		t.Errorf("versions: %s", raw)
	}
	if out, isError := call(t, session, "preview_removal", map[string]any{"file_ids": []any{remake}}); !isError {
		t.Errorf("a remake can be deleted as a version: %v", out)
	}
}
