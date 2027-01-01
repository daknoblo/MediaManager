package config

import (
	"encoding/json"
	"testing"

	"github.com/daknoblo/MediaManager/internal/store"
)

// Without a clear decision nothing may be changed.
func TestFilesAreOnlyChangedAfterADecision(t *testing.T) {
	for raw, want := range map[string]SafetySettings{
		`{}`:                          {WhatIf: true},
		`{"agentsMayDelete":true}`:    {WhatIf: true, AgentsMayDelete: true},
		`{"whatIf":null}`:             {WhatIf: true},
		`{"whatIf":false}`:            {},
		`{"whatIf":true,"other":"x"}`: {WhatIf: true},
	} {
		var got SafetySettings
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got != want {
			t.Errorf("%s: %+v, %v", raw, got, err)
		}
	}
	dir := t.TempDir()
	st, err := store.Open(dir + "/" + DatabaseFileName)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	m, err := LoadStore(dir, st)
	if err != nil || m.Get().Safety != (SafetySettings{WhatIf: true, LoadInPreview: true}) {
		t.Fatalf("a new installation: %+v, %v", m.Get().Safety, err)
	}
	settings := m.Get()
	settings.Safety.WhatIf = false
	if err := m.Save(settings); err != nil {
		t.Fatal(err)
	}
	if m, err = LoadStore(dir, st); err != nil || m.Get().Safety.WhatIf {
		t.Fatalf("the decision did not last: %v", err)
	}
}

// Whoever updates gets the search for gaps with its default, and keeps everything else.
func TestSettingsWithoutTheSearchForGaps(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir + "/" + DatabaseFileName)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := LoadStore(dir, st); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]GapSettings{
		`{"category":"video","reservePercent":15,"survey":{"enabled":true,"perDay":7}}`:                                     Defaults().Downloads.Gaps,
		`{"category":"video","reservePercent":15,"survey":{"enabled":true,"perDay":7},"gaps":{"enabled":false,"perDay":3}}`: {PerDay: 3},
	} {
		rows, err := st.Settings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rows[keyDownloads] = store.Setting{Value: raw}
		if err := st.ReplaceSettings(t.Context(), rows); err != nil {
			t.Fatal(err)
		}
		m, err := LoadStore(dir, st)
		if err != nil {
			t.Fatal(err)
		}
		if d := m.Get().Downloads; d.Gaps != want || d.Category != "video" || d.ReservePercent != 15 || d.Survey != (SurveySettings{Enabled: true, PerDay: 7}) {
			t.Errorf("%s: %+v", raw, d)
		}
	}
}
