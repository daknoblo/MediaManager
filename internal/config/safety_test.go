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
