package finder

import (
	"strings"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
)

func TestParse(t *testing.T) {
	for text, want := range map[string]Query{
		"  Neon   Harbour ":              {Name: "Neon Harbour"},
		"Neon Harbour 2019":              {Name: "Neon Harbour", Year: 2019},
		"Neon Harbour (2019)":            {Name: "Neon Harbour", Year: 2019},
		"Neon Harbour S02E05":            {Name: "Neon Harbour", Scope: domain.Scope{Season: 2, Episode: 5}},
		"neon harbour s2 e5":             {Name: "neon harbour", Scope: domain.Scope{Season: 2, Episode: 5}},
		"Neon Harbour 2x05":              {Name: "Neon Harbour", Scope: domain.Scope{Season: 2, Episode: 5}},
		"Neon Harbour Staffel 2 Folge 5": {Name: "Neon Harbour", Scope: domain.Scope{Season: 2, Episode: 5}},
		"Neon Harbour Staffel 2":         {Name: "Neon Harbour", Scope: domain.Scope{Season: 2}},
		"Neon Harbour season 12":         {Name: "Neon Harbour", Scope: domain.Scope{Season: 12}},
		"Neon Harbour 2011 S02":          {Name: "Neon Harbour", Year: 2011, Scope: domain.Scope{Season: 2}},
		"S02E05 Neon Harbour":            {Name: "Neon Harbour", Scope: domain.Scope{Season: 2, Episode: 5}},
		"1917":                           {Name: "1917"},
		"S01E01":                         {Name: "S01E01"},
		"2012":                           {Name: "2012"},
		"Class of 1999":                  {Name: "Class of", Year: 1999},
		"Neon\x00\u202eHarbour\n":        {Name: "Neon Harbour"},
	} {
		got := Parse(text)
		if got.Name != want.Name || got.Year != want.Year || got.Scope != want.Scope || got.Part != (want.Scope != domain.Scope{}) {
			t.Errorf("%q: %+v", text, got)
		}
	}
	if got := Parse(strings.Repeat("ä", 5000)); len([]rune(got.Text)) != MostQuery {
		t.Errorf("%d letters", len([]rune(got.Text)))
	}
	for _, bad := range []string{"", " ", "\xff\xfe", "\x00", "…", "💿"} {
		if got := Parse(bad); got.words != "" {
			t.Errorf("%q: %+v", bad, got)
		}
	}
}

func TestScore(t *testing.T) {
	// Each name has to fit better than the next one.
	for text, names := range map[string][]string{
		"lantern":           {"Lantern", "Lanterns of Steel", "The Paper Lantern", "Foreverlantern"},
		"Blade Runner 2049": {"Blade Runner 2049", "Blade Runner"},
	} {
		last := 1000
		for _, n := range names {
			got := Parse(text).score([]string{fold(n)}, 0, false)
			if got == 0 || got >= last {
				t.Errorf("%q: %q has %d after %d", text, n, got, last)
			}
			last = got
		}
	}
	for _, c := range []struct {
		text, name string
		year       int
		series     bool
		want       bool
	}{
		{"koenig der wueste", "König der Wüste", 0, false, true},
		{"könig der wüste", "Koenig der Wueste", 0, false, true},
		{"Konig der Wuste", "König der Wüste", 0, false, true},
		{"amelie", "Amélie", 0, false, true},
		{"spiderman", "Spider-Man", 0, false, true},
		{"spider man", "Spiderman", 0, false, true},
		{"Neon Harbuor", "Neon Harbour", 0, true, true},
		{"cartografer", "The Cartographer", 0, false, true},
		{"harbour neon", "Neon Harbour", 0, true, true},
		{"up", "Up", 0, false, true},
		{"x", "X", 0, false, true},
		{"x", "Xenon", 0, false, false},
		{"cat", "Car", 0, false, false},
		{"lost", "Last", 0, true, true},
		{"glass", "Grand Hotel", 0, false, false},
		{"Glasshouse 2015", "Glasshouse", 2015, false, true},
		{"Glasshouse 2015", "Glasshouse", 2016, false, true},
		{"Glasshouse 2015", "Glasshouse", 2004, false, false},
		{"Glasshouse 2015", "Glasshouse", 0, false, true},
		{"Neon Harbour S02E05", "Neon Harbour", 0, true, true},
		{"Neon Harbour S02E05", "Neon Harbour", 0, false, false},
	} {
		if got := Parse(c.text).score([]string{fold(c.name)}, c.year, c.series); (got > 0) != c.want {
			t.Errorf("%q and %q (%d): %d", c.text, c.name, c.year, got)
		}
	}
	// The original name is as good as the one it has here.
	if Parse("neon harbour").score([]string{fold("Neonhafen"), fold("Neon Harbour")}, 0, true) != fitsExactly {
		t.Error("the original name")
	}
}

func FuzzScore(f *testing.F) {
	f.Add("Neon Harbour S02E05 2019", "Neon Harbour")
	f.Add("ß", "ẞ\u0300")
	f.Fuzz(func(_ *testing.T, text, name string) {
		q := Parse(text)
		q.score([]string{fold(name)}, 2019, true)
	})
}
