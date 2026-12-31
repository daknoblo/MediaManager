package source

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestOnlyOwnFilesDropOutOfAServer(t *testing.T) {
	const real, own = "/media/series/Planet/Season 01/S01E01.mkv", "/media/docs/Planet/Season 01/S01E01.mkv"
	planet := []store.OwnFile{{Folder: "docs", Path: "Planet/Season 01/S01E01.mkv"}}
	folders := []string{"docs", "tv/series"}
	for name, v := range map[string]struct {
		files    []store.OwnFile
		episodes []string
		rest     int // episodes that stay
	}{
		"the file itself":                       {planet, []string{own}, 0},
		"Windows and other case":                {planet, []string{`D:\Media\Docs\planet\Season 01\S01E01.mkv`}, 0},
		"a server with other names":             {planet, []string{"/srv/knowledge/Planet/Season 01/S01E01.mkv"}, 0},
		"only the same place in another folder": {planet, []string{real}, 1},
		"both":                                  {planet, []string{real, own}, 1},
		"both with other names":                 {planet, []string{"/srv/a/Planet/Season 01/S01E01.mkv", "/srv/b/Planet/Season 01/S01E01.mkv"}, 2},
		"a server that knows the folder":        {planet, []string{"/x/Planet/Season 01/S01E01.mkv", "/media/docs/Other/S01E01.mkv"}, 2},
		"a twin with other names":               {[]store.OwnFile{{Folder: "docs", Path: planet[0].Path, Twin: true}}, []string{"/srv/a/Planet/Season 01/S01E01.mkv"}, 1},
		"a file without a directory":            {[]store.OwnFile{{Folder: "docs", Path: "S01E01.mkv"}}, []string{real}, 1},
		"among real episodes":                   {planet, []string{"/media/series/Real/S01E01.mkv", own}, 1},
		"decomposed letters":                    {[]store.OwnFile{{Folder: "docs", Path: "Tre\u0301sor/a.mkv"}}, []string{"/media/docs/Tr\u00e9sor/a.mkv"}, 0},
	} {
		item := media.Item{Name: "Series", Type: media.Series}
		for _, p := range v.episodes {
			item.Episodes = append(item.Episodes, media.Item{Path: p})
		}
		rest, named := newOwnFiles(v.files, folders).split([]media.Item{item})
		stay, gone := 0, 0
		for _, i := range rest {
			stay += len(i.Episodes)
		}
		for _, i := range named {
			gone += len(i.Episodes)
		}
		if stay != v.rest || gone != len(v.episodes)-v.rest || (v.rest == 0 && len(rest) != 0) {
			t.Errorf("%s: %d stay, %d are own ones", name, stay, gone)
		}
	}
}
