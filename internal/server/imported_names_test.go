package server

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func upload(t *testing.T, f *accessFixture, path, who, name string, data []byte, extra url.Values) (int, string) {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for k, v := range extra {
		_ = m.WriteField(k, v[0])
	}
	p, err := m.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Write(data)
	_ = m.Close()
	w := f.send("POST", path, who, url.Values{}, func(r *http.Request) {
		r.ContentLength, r.Body = int64(body.Len()), io.NopCloser(&body)
		r.Header.Set("Content-Type", m.FormDataContentType())
	})
	return w.Code, w.Header().Get("Location")
}

func TestTextOfAnImportStaysWithItsOwner(t *testing.T) {
	fakeTMDB(t, map[string]string{"/movie/7": `{"id":7,"title":"Glasshouse","original_title":"Glasshouse","release_date":"2015-03-01"}`})
	f := newAccessFixture(t)
	settings := f.cfg.Get()
	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"alice", "bob"} {
		f.account(t, n+"@example.com", f.roleID(t, "User"))
	}
	columns := url.Values{"from": {"table"}, "column_title": {"0"}, "column_tmdb": {"1"}}
	if code, loc := upload(t, f, "/history/import", "alice@example.com", "a.csv", []byte("title,tmdb\nAlice secret diary note,movie/7\n"), columns); code != http.StatusSeeOther {
		t.Fatal("alice", code, loc)
	}
	if code, loc := upload(t, f, "/history/import", "bob@example.com", "b.csv", []byte("title,tmdb\nGlasshouse,movie/7\n"), columns); code != http.StatusSeeOther {
		t.Fatal("bob", code, loc)
	}
	show := func(who, page string) {
		w := f.send("GET", page, who, nil)
		if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "Alice secret diary note") {
			t.Errorf("%s reads the text of somebody else on %s", who, page)
		}
	}
	show("bob@example.com", "/history/matches")
	show("bob@example.com", "/history")
	if code, loc := upload(t, f, "/collection/import", testAdmin, "c.json", []byte(`{"watchCollection":[{"type":"Movie","tmdbId":7,"title":"Glasshouse","year":2015}]}`), nil); code != http.StatusSeeOther {
		t.Fatal("admin imports the collection", code, loc)
	}
	show(testAdmin, "/collection")
	show("bob@example.com", "/collection")
	if !strings.Contains(f.send("GET", "/collection", "bob@example.com", nil).Body.String(), "Glasshouse") {
		t.Error("the name of the collection is lost")
	}
}

// Somebody without any permission must not find out which titles are stored by importing
// their numbers.
func TestAnImportDoesNotTellWhatIsStored(t *testing.T) {
	f := newFilesFixture(t) // "Pale Horizon" (4) exists only in the hidden folder
	settings := f.cfg.Get()
	settings.TMDB.APIKey = "fixture"
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	columns := url.Values{"from": {"table"}, "column_title": {"0"}, "column_tmdb": {"1"}}
	if code, to := upload(t, f, "/history/import", "user@example.com", "a.csv", []byte("title,tmdb\nmy own words,movie/4\nother words,movie/9\n"), columns); code != http.StatusSeeOther {
		t.Fatal(code, to)
	}
	for _, page := range []string{"/history/matches", "/history/matches?q=Pale"} {
		body := f.send("GET", page, "user@example.com", nil).Body.String()
		if strings.Contains(body, "Pale Horizon") {
			t.Errorf("%s names a title of the hidden folder", page)
		}
		if page == "/history/matches" && (!strings.Contains(body, "my own words") || !strings.Contains(body, "other words")) {
			t.Error("the own names are missing")
		}
	}
}
