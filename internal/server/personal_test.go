package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
	"github.com/daknoblo/MediaManager/internal/planning"
)

// upload sends a file like the form without JavaScript does.
func (f *accessFixture) upload(t *testing.T, email string, file []byte) (code int, location string) {
	t.Helper()
	w := f.uploadWith(t, email, file)
	return w.Code, w.Header().Get("Location")
}

// uploadWith hands in a file with further fields of the form.
func (f *accessFixture) uploadWith(t *testing.T, email string, file []byte, fields ...string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("_epoch", f.cfg.Gate().Token())
	for i := 0; i+1 < len(fields); i += 2 {
		_ = form.WriteField(fields[i], fields[i+1])
	}
	part, err := form.CreateFormFile("file", "history.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(file)
	_ = form.Close()
	return f.send("POST", importPath, email, nil, func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(&body), int64(body.Len())
		r.Header.Set("Content-Type", form.FormDataContentType())
	})
}

// runTasks works in the background until the page contains the text.
func (f *accessFixture) runTasks(t *testing.T, email, path, want string) string {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.tasks.Run(ctx) }()
	defer func() { stop(); <-done }()
	for range 200 {
		if body := f.send("GET", path, email, nil).Body.String(); strings.Contains(body, want) {
			return body
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s never shows %q", path, want)
	return ""
}

func historyFixture(t *testing.T) (*accessFixture, *bytes.Buffer) {
	t.Helper()
	f := planningFixture(t)
	settings := f.cfg.Get()
	settings.TMDB.APIKey = "fixture"
	settings.Scan.TMDBRateLimitRPS = 50
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	fakeTMDB(t, map[string]string{
		"/movie/7":      `{"id":7,"title":"Secret favourite","release_date":"2001-02-03"}`,
		"/movie/8":      `{"id":8,"title":"Something new","release_date":"2010-02-03"}`,
		"/search/movie": `{"results":[{"id":7,"title":"Secret favourite","release_date":"2001-02-03","vote_count":90}]}`,
		"/search/tv":    `{"results":[]}`,
	})
	logs := &bytes.Buffer{}
	f.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	useStore(f.Server, testStore(f.Server))
	f.handler = f.Handler()
	return f, logs
}

const historyFile = "Title,Date\n\"Secret favourite\",\"03.12.2024\"\n\"Secret mystery evening\",\"24.12.2024\"\n"

func TestHistoryStaysWithItsOwner(t *testing.T) {
	f, logs := historyFixture(t)
	if code, to := f.upload(t, "alice@example.com", []byte(historyFile)); code != http.StatusSeeOther || to != "/history#import" {
		t.Fatalf("%d %s", code, to)
	}
	f.runTasks(t, "alice@example.com", "/history", `id="apply-import"`)
	if body := f.send("GET", "/watchlist", "alice@example.com", nil).Body.String(); strings.Contains(body, "Secret favourite") {
		t.Error("an import counts before it was accepted")
	}
	if w := f.send("POST", "/history/apply", "alice@example.com", url.Values{"statuses": {"1"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/history?done=applied" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	f.runTasks(t, "alice@example.com", "/watchlist?status=watched", "Secret favourite")

	review := f.send("GET", "/history/review", "alice@example.com", nil).Body.String()
	card := regexp.MustCompile(`name="card" value="(\d+)"`).FindStringSubmatch(review)
	if card == nil || !strings.Contains(review, "Secret mystery evening") {
		t.Fatal("the unclear name is not in the review")
	}

	secrets := []string{"Secret favourite", "Secret mystery", "movie/7", "movie:7"}
	for _, other := range []string{"bob@example.com", testAdmin} {
		for _, path := range []string{"/", "/history", "/history?q=Secret", "/partials/history", "/history/review", "/history/matches", "/history/export", "/suggestions", "/partials/for-you",
			"/providers/check", "/watchlist", "/wishes", "/profile", "/history/review/" + card[1]} {
			w := f.send("GET", path, other, nil)
			body := w.Body.String()
			if w.Code != http.StatusOK && !strings.HasPrefix(path, "/history/review/") {
				t.Errorf("%s for %s: %d", path, other, w.Code)
			}
			for _, secret := range secrets {
				if strings.Contains(strings.ReplaceAll(body, `value="Secret"`, ""), secret) {
					t.Errorf("%s shows %s the history of somebody else", path, other)
				}
			}
		}
		if w := f.send("GET", "/history/review/"+card[1], other, nil); w.Code != http.StatusNotFound {
			t.Errorf("foreign name: %d", w.Code)
		}
		// Neither the number of a name nor a user in the form reaches somebody else.
		f.send("POST", "/history/review", other, url.Values{"card": {card[1]}, "pick-" + card[1]: {"ignore"}, "user_id": {"2"}})
		f.send("POST", "/history/delete", other, url.Values{"confirm": {"yes"}, "user_id": {"2"}})
	}
	if body := f.send("GET", "/history/review", "alice@example.com", nil).Body.String(); !strings.Contains(body, "Secret mystery evening") {
		t.Error("somebody else decided about the own history")
	}
	for _, path := range []string{"/logs", "/partials/log", "/partials/activity", "/audit", "/users", "/export/sync", "/export/settings"} {
		body := f.send("GET", path, testAdmin, nil).Body.String()
		for _, secret := range secrets {
			if strings.Contains(body, secret) {
				t.Errorf("%s shows administrators a history", path)
			}
		}
	}
	for _, e := range f.audited(t) {
		if text := e.Detail + e.ObjectID; strings.Contains(text, "Secret") || strings.Contains(text, "7") && strings.HasPrefix(e.Action, "history.") {
			t.Errorf("the audit log names a title: %+v", e)
		}
	}
	for _, secret := range append(secrets, "/history/review/"+card[1]) {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log contains %q", secret)
		}
	}

	export := f.send("GET", "/history/export", "alice@example.com", nil)
	if !strings.Contains(export.Body.String(), "2024-12-03,movie,Secret favourite") || export.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%v %s", export.Header(), export.Body)
	}
	if w := f.send("POST", "/history/delete", "alice@example.com", nil); w.Code != http.StatusBadRequest {
		t.Errorf("deleted without confirmation: %d", w.Code)
	}
	f.send("POST", "/history/delete", "alice@example.com", url.Values{"confirm": {"yes"}})
	for _, path := range []string{"/history", "/history/review", "/history/matches", "/history/export", "/watchlist", "/"} {
		if body := f.send("GET", path, "alice@example.com", nil).Body.String(); strings.Contains(body, "Secret") {
			t.Errorf("%s still shows the deleted history", path)
		}
	}
}

func TestTheColumnsOfAnUnknownTableAreAsked(t *testing.T) {
	f, logs := historyFixture(t)
	file := []byte("Seen,What,<b>Extra</b>\n3/2/2024,Secret favourite,\"<script>x</script>\"\n")
	w := f.uploadWith(t, "alice@example.com", file)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "data-table") || !strings.Contains(body, "Secret favourite") || strings.Contains(body, "<b>Extra") || strings.Contains(body, "<script>x") {
		t.Fatalf("%d %s", w.Code, body)
	}
	// Only the order of day and month is left to answer, everything else stays chosen.
	fields := []string{"from", "disneyplus", "column_title", "1", "column_date", "0"}
	body = f.uploadWith(t, "alice@example.com", file, fields...).Body.String()
	if !strings.Contains(body, `name="dates"`) || !strings.Contains(body, `<option value="disneyplus" selected`) || !strings.Contains(body, `<option value="1" selected`) {
		t.Fatal(body)
	}
	if w = f.uploadWith(t, "alice@example.com", file, append(fields, "dates", "day")...); w.Header().Get("Location") != "/history#import" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	for _, bad := range [][]string{{"from", "somewhere", "column_title", "1"}, {"from", "table", "column_title", "9"}} {
		if w := f.uploadWith(t, "bob@example.com", file, bad...); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "error=") {
			t.Errorf("%v: %d %s", bad, w.Code, w.Header().Get("Location"))
		}
	}
	if strings.Contains(logs.String(), "Secret") {
		t.Error("the log names a title")
	}
}

func TestUploadsAreLimited(t *testing.T) {
	f, _ := historyFixture(t)
	big := append([]byte("Title,Date\n"), bytes.Repeat([]byte("\"A\",\"03.12.2024\"\n"), maxUpload/16)...)
	for name, tc := range map[string]struct {
		file []byte
		want string
	}{
		"too large":  {big, "tooLarge"},
		"many lines": {append([]byte("Title,Date\n"), bytes.Repeat([]byte("\"A\",\"03.12.2024\"\n"), 100_001)...), "tooLarge"},
		"foreign":    {[]byte("<html>no history</html>"), "format"},
		"binary":     {[]byte{0, 1, 2, 3, 0xff, 0xfe}, "format"},
		"empty":      {nil, "format"},
	} {
		if code, to := f.upload(t, "alice@example.com", tc.file); code != http.StatusSeeOther || to != "/history?error="+tc.want+"#import" {
			t.Errorf("%s: %d %s", name, code, to)
		}
	}
	// Only the import takes large requests.
	if w := f.send("POST", "/ratings", "alice@example.com", url.Values{"kind": {"movie"}, "id": {"7"}, "rating": {"1"}, "x": {strings.Repeat("a", maxRequestBody)}}); w.Code != http.StatusBadRequest {
		t.Errorf("large form: %d", w.Code)
	}
	// Two people can hand in the same file; one person cannot start twice.
	if code, to := f.upload(t, "alice@example.com", []byte(historyFile)); code != http.StatusSeeOther || to != "/history#import" {
		t.Errorf("%d %s", code, to)
	}
	if _, to := f.upload(t, "alice@example.com", []byte(historyFile)); to != "/history?error=open#import" {
		t.Errorf("second import: %s", to)
	}
	if _, to := f.upload(t, "bob@example.com", []byte(historyFile)); to != "/history#import" {
		t.Errorf("import of somebody else: %s", to)
	}
}

func (f *accessFixture) role(t *testing.T, name string, perms ...domain.Permission) *int64 {
	t.Helper()
	if err := f.access.Gate.Accounts.CreateRole(t.Context(), f.admin, name, perms); err != nil {
		t.Fatal(err)
	}
	return f.roleID(t, name)
}

func TestWishesNeedTheirRights(t *testing.T) {
	f, _ := historyFixture(t)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 8, Name: "Something new", ReleaseDate: "2010-02-03"})
	wisher := f.role(t, "Wisher", domain.Wish)
	f.account(t, "carol@example.com", wisher)
	f.account(t, "dave@example.com", wisher)
	f.account(t, "erin@example.com", f.role(t, "Approver", domain.WishApprove))
	wish := url.Values{"kind": {"movie"}, "id": {"8"}, "note": {"Please <b>soon</b>"}}

	if w := f.send("POST", "/wishes", "bob@example.com", wish); w.Code != http.StatusForbidden {
		t.Errorf("wish without the right: %d", w.Code)
	}
	if body := f.send("GET", "/title/movie/8", "bob@example.com", nil).Body.String(); strings.Contains(body, `action="/wishes"`) {
		t.Error("the form is offered without the right")
	}
	for i, want := range []string{"/title/movie/8?wish=created", "/title/movie/8?wish-error=duplicate"} {
		if w := f.send("POST", "/wishes", "carol@example.com", wish); w.Header().Get("Location") != want {
			t.Errorf("wish %d: %d %s", i, w.Code, w.Header().Get("Location"))
		}
	}
	id := regexp.MustCompile(`data-wish="(\d+)"`).FindStringSubmatch(f.send("GET", "/wishes", "carol@example.com", nil).Body.String())[1]
	if body := f.send("GET", "/wishes", "dave@example.com", nil).Body.String(); strings.Contains(body, "Something new") {
		t.Error("wishes of others are visible")
	}
	if w := f.send("POST", "/wishes/"+id+"/withdraw", "dave@example.com", nil); !strings.Contains(w.Header().Get("Location"), "wish-error=gone") {
		t.Errorf("withdrawn by somebody else: %s", w.Header().Get("Location"))
	}
	for _, who := range []string{"carol@example.com", "bob@example.com"} {
		if w := f.send("POST", "/wishes/"+id+"/decide", who, url.Values{"decision": {"approve"}}); w.Code != http.StatusForbidden {
			t.Errorf("%s decides: %d", who, w.Code)
		}
	}
	if body := f.send("GET", "/", "erin@example.com", nil).Body.String(); !strings.Contains(body, `href="/wishes"`) {
		t.Error("nothing leads to the open wish")
	}
	body := f.send("GET", "/wishes", "erin@example.com", nil).Body.String()
	if !strings.Contains(body, "Something new") || !strings.Contains(body, "Please &lt;b&gt;soon&lt;/b&gt;") || strings.Contains(body, `name="collect"`) {
		t.Error("the request is incomplete or offers the shared collection without the right for it")
	}
	// Without the right for the shared collection nothing is added to it.
	w := f.send("POST", "/wishes/"+id+"/decide", "erin@example.com", url.Values{"decision": {"reject"}, "answer": {"It is on a service we have"}, "collect": {"1"}})
	if w.Header().Get("Location") != "/wishes?wish=decided" {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
	}
	if entries, _, err := testStore(f.Server).VirtualEntries(t.Context()); err != nil || len(entries) != 0 {
		t.Errorf("%v, %v", entries, err)
	}
	if body := f.send("GET", "/wishes", "carol@example.com", nil).Body.String(); !strings.Contains(body, "It is on a service we have") {
		t.Error("the person does not see the answer")
	}
}

func TestOneDecisionCountsForEverybodyWhoAsked(t *testing.T) {
	f, _ := historyFixture(t)
	knownTitle(t, f.Server, media.Title{Kind: media.MediaMovie, TMDBID: 8, Name: "Something new", ReleaseDate: "2010-02-03"})
	wisher := f.role(t, "Wisher", domain.Wish)
	for _, email := range []string{"carol@example.com", "dave@example.com"} {
		f.account(t, email, wisher)
		// A wish of somebody else is no reason to refuse one, and not mentioned.
		if w := f.send("POST", "/wishes", email, url.Values{"kind": {"movie"}, "id": {"8"}}); w.Header().Get("Location") != "/title/movie/8?wish=created" {
			t.Fatalf("%d %s", w.Code, w.Header().Get("Location"))
		}
	}
	requests := regexp.MustCompile(`data-request="(\d+)"`).FindAllStringSubmatch(f.send("GET", "/wishes", testAdmin, nil).Body.String(), -1)
	if len(requests) != 1 {
		t.Fatalf("%d requests for the same movie", len(requests))
	}
	f.send("POST", "/wishes/"+requests[0][1]+"/decide", testAdmin, url.Values{"decision": {"approve"}, "collect": {"1"}})
	for _, email := range []string{"carol@example.com", "dave@example.com"} {
		if body := f.send("GET", "/wishes", email, nil).Body.String(); !strings.Contains(body, f.catalog.For("en").T("wish.state.approved")) {
			t.Errorf("%s does not see the decision", email)
		}
	}
	if entries, _, err := testStore(f.Server).VirtualEntries(t.Context()); err != nil || len(entries) != 1 {
		t.Errorf("virtual collection: %v, %v", entries, err)
	}
	// What the library has is refused.
	if w := f.send("POST", "/wishes", testAdmin, url.Values{"kind": {"tv"}, "id": {"42"}, "season": {"9"}}); !strings.Contains(w.Header().Get("Location"), "wish-error=invalid") {
		t.Errorf("season that does not exist: %s", w.Header().Get("Location"))
	}
}

func TestOnlyAdministratorsLinkMediaServerAccounts(t *testing.T) {
	f, _ := historyFixture(t)
	u := f.account(t, "manager@example.com", f.role(t, "Manager", domain.Users))
	path := "/users/" + strconv.FormatInt(u.ID, 10) + "/media-server"
	for _, method := range []string{"GET", "POST"} {
		if w := f.send(method, path, "manager@example.com", url.Values{"source": {"home"}, "account": {"a1"}}); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", method, w.Code)
		}
	}
	if body := f.send("GET", "/users", "manager@example.com", nil).Body.String(); strings.Contains(body, "/media-server") {
		t.Error("the link is offered to somebody who may not use it")
	}
}

func TestUnsuitableRegionIsPointedOut(t *testing.T) {
	f, _ := historyFixture(t)
	settings := f.cfg.Get()
	settings.TMDB.Region, settings.Locale, settings.Scan.TMDBRateLimitRPS = "US", config.LocaleDE, 1
	if err := f.cfg.Save(settings); err != nil {
		t.Fatal(err)
	}
	if w := f.send("POST", "/watchlist", "alice@example.com", url.Values{"kind": {"movie"}, "id": {"7"}, "status": {"planned"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("%d", w.Code)
	}
	const mark = "data-region-hint"
	if body := f.send("GET", "/", "alice@example.com", nil).Body.String(); strings.Contains(body, mark) {
		t.Error("the hint is shown to somebody who cannot change the region")
	}
	if w := f.send("POST", "/settings/region", "alice@example.com", url.Values{"choice": {"apply"}}); w.Code != http.StatusForbidden || f.cfg.Get().TMDB.Region != "US" {
		t.Errorf("%d", w.Code)
	}
	if body := f.send("GET", "/", testAdmin, nil).Body.String(); !strings.Contains(body, mark) {
		t.Fatal("the hint is missing")
	}
	f.send("POST", "/settings/region", testAdmin, url.Values{"choice": {"keep"}})
	if body := f.send("GET", "/", testAdmin, nil).Body.String(); strings.Contains(body, mark) || f.cfg.Get().TMDB.Region != "US" {
		t.Error("the hint returns although the region is wanted")
	}
	// Another unsuitable region is a new situation.
	if _, err := f.cfg.UpdateGlobals(func(s *config.Settings) error { s.TMDB.Region = "GB"; return nil }); err != nil {
		t.Fatal(err)
	}
	f.send("POST", "/settings/region", testAdmin, url.Values{"choice": {"apply"}})
	if got := f.cfg.Get(); got.TMDB.Region != "DE" || got.Scan.TMDBRateLimitRPS != recommendedRate {
		t.Errorf("region %s, %v requests", got.TMDB.Region, got.Scan.TMDBRateLimitRPS)
	}
	// What people follow gets the offers of the new region right away.
	open, err := testStore(f.Server).OpenTasks(t.Context(), planning.TaskFollow)
	if err != nil || len(open) != 1 {
		t.Errorf("%d titles are loaded again, %v", len(open), err)
	}
}

func TestACollectionIsTakenOver(t *testing.T) {
	f := newAccessFixture(t)
	st := testStore(f.Server)
	if err := st.MutateVirtual(t.Context(), media.VirtualEntry{Type: media.Movie, TMDBID: 7, Title: "Glashaus"}, false); err != nil {
		t.Fatal(err)
	}
	send := func(text string) string {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		_ = form.WriteField("_epoch", f.cfg.Gate().Token())
		part, _ := form.CreateFormFile("file", "export.json")
		_, _ = part.Write([]byte(text))
		_ = form.Close()
		return f.send("POST", collectionPath, testAdmin, nil, func(r *http.Request) {
			r.Body, r.ContentLength = io.NopCloser(&body), int64(body.Len())
			r.Header.Set("Content-Type", form.FormDataContentType())
		}).Header().Get("Location")
	}
	const good = `{"type":"Series","tmdbId":42,"title":"Harbour Lights","year":2020,"poster":"/abc.jpg","addedAt":"2026-01-01T00:00:00Z"}`
	for name, text := range map[string]string{"no JSON": "Title,Date", "no collection": `{"watchCollection":[]}`, "an unknown kind": `{"watchCollection":[` + good + `,{"type":"Song","tmdbId":1,"title":"x"}]}`, "no name": `{"watchCollection":[{"type":"Movie","tmdbId":1}]}`} {
		if to := send(text); to != "/collection?error=format#import" {
			t.Errorf("%s: %s", name, to)
		}
	}
	if list, _, err := st.VirtualEntries(t.Context()); err != nil || len(list) != 1 {
		t.Fatalf("something of a refused file was taken: %+v %v", list, err)
	}
	// Exports have the whole inventory in them and can be large.
	file := `{"catalog":{"items":[{"name":"` + strings.Repeat("x", 2*maxUpload) + `"}]},"watchCollection":[{"type":"Movie","tmdbId":7,"title":"Glasshouse","year":2015,"poster":"https://elsewhere.example/x.jpg"},` + good + `],"run":null}`
	if to := send(file); to != "/collection?added=1&known=1#import" {
		t.Fatal(to)
	}
	list, _, err := st.VirtualEntries(t.Context())
	if err != nil || len(list) != 2 || list[0].Title != "Glashaus" || list[1].Poster != "/abc.jpg" {
		t.Errorf("%+v %v", list, err)
	}
}
