package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/ai"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/i18n"
)

func TestMetadataProvidersKeepTMDBFieldsInOneDialog(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "de"} {
		tr := catalog.For(locale)
		d := SettingsData{Layout: Layout{T: tr}, Tab: "metadata", Settings: config.Defaults(), HasTMDBKey: true}
		var b bytes.Buffer
		if err := Settings(d).Render(testContext(), &b); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		if strings.Count(html, `data-metadata-provider=`) != 2 || !strings.Contains(html, `data-metadata-tiles`) || !strings.Contains(html, `sm:grid-cols-2`) {
			t.Fatal("metadata overview needs TMDB and IMDb tiles in a responsive grid")
		}
		start := strings.Index(html, `<dialog id="metadata-tmdb-dialog"`)
		if start < 0 {
			t.Fatal("TMDB dialog missing")
		}
		end := strings.Index(html[start:], "</dialog>") + start
		if end < start {
			t.Fatal("TMDB dialog missing")
		}
		dialog := html[start:end]
		for _, field := range []string{"tmdb_api_key", "scan_rate", "scan_episode_ratings", "cache_refresh_enabled", "cache_refresh_interval", "cache_refresh_percent", "cache_cleanup_enabled", "cache_cleanup_max_age"} {
			if strings.Count(html, `name="`+field+`"`) != 1 || !strings.Contains(dialog, `name="`+field+`"`) {
				t.Fatalf("field %s must exist only inside the TMDB dialog", field)
			}
		}
		if strings.Contains(html, `name="ai_`) {
			t.Fatal("AI settings have a page of their own")
		}
		for _, asset := range []string{"tmdb-mark.svg", "imdb-mark.svg"} {
			if !strings.Contains(html, asset) {
				t.Fatal("local provider logo missing")
			}
		}
		if strings.Contains(html, `metadata-imdb-dialog`) || !strings.Contains(html, tr.T("metadata.imdbDescription")) {
			t.Fatal("IMDb must remain an explicit unavailable placeholder")
		}
		if strings.Count(html, `<form`) != 2 || // with the search in the header
			strings.Contains(dialog, `<form`) {
			t.Fatal("provider dialog must reuse the tab form without nested/duplicate forms")
		}
	}
}

func TestAISettingsExplainWhatIsMissing(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "de"} {
		tr := catalog.For(locale)
		render := func(v ai.View) string {
			t.Helper()
			var b bytes.Buffer
			settings := config.Defaults()
			settings.AI.Deployment = "gone/model"
			if err := Settings(SettingsData{Layout: Layout{T: tr}, Tab: "ai", Settings: settings, AI: v}).Render(testContext(), &b); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(b.String(), ">ai.") {
				t.Fatal("untranslated text")
			}
			return b.String()
		}
		for name, tc := range map[string]struct {
			view ai.View
			want string
		}{
			"variables":  {ai.View{Azure: true, Missing: []string{"AZURE_CLIENT_ID"}}, "AZURE_CLIENT_ID"},
			"role":       {ai.View{Azure: true, Problem: "azure.reader_missing"}, "Reader"},
			"group role": {ai.View{Azure: true, Notices: []ai.Notice{{Code: "group_denied"}}, Models: []ai.Model{{Value: "a/b", Label: "b"}}}, "Reader"},
			"lost model": {ai.View{Azure: true, Models: []ai.Model{{Value: "a/b", Label: "b"}}}, "gone/model"},
		} {
			html := render(tc.view)
			if !strings.Contains(html, tc.want) || strings.Contains(html, `name="ai_endpoint"`) {
				t.Errorf("%s: %q is not explained", name, tc.want)
			}
		}
		if html := render(ai.View{}); !strings.Contains(html, `name="ai_endpoint"`) || strings.Contains(html, `name="ai_deployment"`) {
			t.Error("without Azure, the endpoint is configured here")
		}
	}
}
