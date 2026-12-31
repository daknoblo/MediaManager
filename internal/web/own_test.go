package web

import "testing"

func TestCommonTitle(t *testing.T) {
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{nil, ""},
		{[]string{"family-evening-part-2"}, "family evening part 2"},
		{[]string{"Harbour Voices Teil 1", "Harbour Voices Teil 2", "harbour voices Teil 10"}, "Harbour Voices"},
		{[]string{"Harbour - Arrival", "Harbour - Storm"}, "Harbour"},
		{[]string{"One", "Another"}, ""},
	} {
		if got := commonTitle(tc.names); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.names, got, tc.want)
		}
	}
}
